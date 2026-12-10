-- name: StartAgentRun :one
-- Starts a run, unless one is already running on the case (then nothing is returned).
INSERT INTO agent_runs (case_id, evidence_hash, state, requested_by, started_at)
VALUES ($1, $2, 'running', $3, $4)
ON CONFLICT (case_id) WHERE state = 'running' DO NOTHING
RETURNING *;

-- name: InsertDiscardedAgentRun :exec
INSERT INTO agent_runs (case_id, evidence_hash, state, requested_by, started_at, finished_at)
VALUES ($1, $2, 'discarded', $3, $4, $4);

-- name: FinishAgentRun :execrows
-- Records a run's result, only while it's still running: a run settled meanwhile keeps its result.
UPDATE agent_runs SET state = @state, reason = @reason, finished_at = @finished_at, model = @model,
    input_tokens = @input_tokens, output_tokens = @output_tokens, cost_microusd = @cost_microusd,
    summary = @summary, template = @template, reply_draft = @reply_draft, claims = @claims,
    proposal = @proposal, dropped = @dropped
WHERE id = @id AND state = 'running';

-- name: LatestAgentRun :one
SELECT * FROM agent_runs WHERE case_id = $1 AND state <> 'discarded' ORDER BY id DESC LIMIT 1;

-- name: DoneAgentRunForEvidence :one
-- A model's suggestion on exactly this evidence: reused instead of asking again.
SELECT * FROM agent_runs WHERE case_id = $1 AND evidence_hash = $2 AND state = 'done' ORDER BY id DESC LIMIT 1;

-- name: AgentSpendSince :one
SELECT coalesce(sum(cost_microusd), 0)::bigint FROM agent_runs WHERE started_at >= $1;

-- name: AgentRunCountsSince :many
SELECT state, coalesce(reason, '')::varchar AS reason, count(*) AS runs FROM agent_runs
WHERE started_at >= $1 GROUP BY state, reason ORDER BY state, reason;

-- name: AgentDroppedSince :one
SELECT coalesce(sum(jsonb_array_length(dropped)), 0)::bigint FROM agent_runs WHERE started_at >= $1;

-- name: AgentCandidates :many
-- Open cases worth the agent's time and not yet run on: withdrawals held or flagged by the checks,
-- open alerts, and open trade reviews. Approve-recommended withdrawals are left alone (cost).
SELECT c.* FROM cases c
WHERE NOT EXISTS (SELECT 1 FROM agent_runs r WHERE r.case_id = c.id)
  AND (
    (c.case_type = 'withdrawal' AND c.status IN ('queued', 'claimed', 'on_hold') AND
        (SELECT r.outcome FROM recommendations r WHERE r.case_id = c.id ORDER BY r.id DESC LIMIT 1) IN ('hold', 'reject'))
    OR (c.case_type = 'alert' AND c.status IN ('open', 'triaging'))
    OR (c.case_type = 'trade_review' AND c.status IN ('opened', 'under_review', 'escalated'))
  )
-- Newest first: a case just opened is ready by the time someone opens it; a backlog drains behind.
ORDER BY c.opened_at DESC
LIMIT $1;

-- name: WithdrawalDecisionTimesSince :many
-- Each withdrawal a person decided since a moment: when it opened, when it was decided, and
-- whether a model's suggestion was ready before the decision. The ops page compares the groups.
SELECT c.id, c.case_type, c.opened_at, min(d.decided_at)::timestamptz AS decided_at,
    EXISTS (SELECT 1 FROM agent_runs r WHERE r.case_id = c.id AND r.state = 'done' AND r.finished_at <= min(d.decided_at)) AS with_agent
FROM decisions d JOIN cases c ON c.id = d.case_id
WHERE d.decided_by IS NOT NULL -- A person's decision; auto-cleared ones aren't analyst time.
GROUP BY c.id, c.case_type, c.opened_at
HAVING min(d.decided_at) >= @since::timestamptz;

-- name: ResolutionTimesSince :many
-- The same for alerts and trade reviews, decided through a case resolution.
SELECT c.id, c.case_type, c.opened_at, min(x.resolved_at)::timestamptz AS decided_at,
    EXISTS (SELECT 1 FROM agent_runs r WHERE r.case_id = c.id AND r.state = 'done' AND r.finished_at <= min(x.resolved_at)) AS with_agent
FROM case_resolutions x JOIN cases c ON c.id = x.case_id
WHERE c.case_type IN ('alert', 'trade_review')
GROUP BY c.id, c.case_type, c.opened_at
HAVING min(x.resolved_at) >= @since::timestamptz;

-- name: PastCasesForCustomer :many
-- The customer's other cases, newest first: the agent's "similar past cases".
SELECT id, case_type, status, opened_at FROM cases
WHERE customer_id = @customer_id AND id <> @case_id
ORDER BY opened_at DESC LIMIT 10;
