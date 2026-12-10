// How agent suggestions read: advice beside the recommendation, never the recommendation.
import type { components } from '@/api/schema'

export type AgentView = components['schemas']['AgentView']
export type AgentSuggestion = components['schemas']['AgentSuggestion']
export type AgentMetrics = components['schemas']['AgentMetrics']

export const FALLBACK_WORDS: Record<string, string> = {
  unavailable: "the model didn't answer",
  timeout: 'the model took longer than 30 seconds',
  over_budget: "this month's agent budget is spent",
  malformed: "the model's answer couldn't be read",
  refused: 'the model declined',
  no_model: 'no model is configured',
}

export const DROP_WORDS: Record<string, string> = {
  uncited: 'cited no record',
  unknown_record: "cited a record that isn't in the evidence",
  out_of_procedure: "isn't an action the procedure allows here",
}

export const ACTION_WORDS: Record<string, string> = {
  approve: 'Approve', hold: 'Hold', reject: 'Reject', request_documents: 'Request documents', propose_restrict: 'Propose a restriction',
  actioned: 'Close as actioned', dismissed: 'Dismiss', no_action: 'No action', void_promo: 'Void the promo bonus',
  restrict_proposed: 'Propose a restriction', escalate: 'Escalate to ops',
}

// Micro-dollars as dollars: four places for fractions of a cent, two otherwise.
export const usdFromMicro = (micro: number) => `$${(micro / 1_000_000).toFixed(micro > 0 && micro < 10_000 ? 4 : 2)}`
