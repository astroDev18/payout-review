-- name: InsertDocumentRequest :exec
INSERT INTO document_requests (id, customer_id, reason_code, reason, requested_from, follow_up_of,
    propose_unrestrict, deadline_days, requested_by, requested_at, vendor, idempotency_key,
    vendor_state, next_vendor_attempt_at)
VALUES (@id, @customer_id, @reason_code, @reason, @requested_from, @follow_up_of,
    @propose_unrestrict, @deadline_days, @requested_by, @requested_at, @vendor, @idempotency_key,
    'pending', @requested_at);

-- name: GetDocumentRequest :one
SELECT * FROM document_requests WHERE id = $1;

-- name: GetDocumentRequestForUpdate :one
SELECT * FROM document_requests WHERE id = $1 FOR UPDATE;

-- name: InsertDocumentItem :one
INSERT INTO document_items (request_id, kind, state) VALUES ($1, $2, 'requested') RETURNING *;

-- name: ListDocumentItems :many
SELECT * FROM document_items WHERE request_id = $1 ORDER BY id;

-- name: GetDocumentItemForUpdate :one
SELECT * FROM document_items WHERE id = $1 AND request_id = $2 FOR UPDATE;

-- name: ReceiveDocumentItem :exec
UPDATE document_items
SET state = 'received', vendor_document_ref = @vendor_document_ref, vendor_result = @vendor_result,
    vendor_findings = @vendor_findings, received_via = @received_via, received_at = @received_at,
    attached_by = @attached_by, attach_note = @attach_note
WHERE id = @id;

-- name: DecideDocumentItem :exec
UPDATE document_items
SET state = @state, decided_by = @decided_by, decided_at = @decided_at, reject_reason = @reject_reason
WHERE id = @id;

-- name: InsertDocumentCheck :one
INSERT INTO document_checks (item_id, kind, check_name, result, note, vendor_said, checked_by, checked_at)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8) RETURNING *;

-- name: ListDocumentChecks :many
SELECT c.* FROM document_checks c JOIN document_items i ON i.id = c.item_id
WHERE i.request_id = $1 ORDER BY c.id;

-- name: DocumentChecklist :many
SELECT * FROM document_checklist ORDER BY kind, position;

-- name: ListDocumentRequests :many
SELECT sqlc.embed(r), sqlc.embed(c)
FROM document_requests r JOIN cases c ON c.id = r.id
WHERE c.status = ANY(@statuses::text[])
ORDER BY c.opened_at DESC
LIMIT 200;

-- name: DocumentRequestsForCustomer :many
SELECT sqlc.embed(r), sqlc.embed(c)
FROM document_requests r JOIN cases c ON c.id = r.id
WHERE r.customer_id = $1 ORDER BY c.opened_at DESC;

-- name: DueVendorCreations :many
SELECT r.* FROM document_requests r JOIN cases c ON c.id = r.id
WHERE r.vendor_request_id IS NULL AND c.status = 'requested' AND r.next_vendor_attempt_at <= @now
ORDER BY r.next_vendor_attempt_at
LIMIT 50
FOR UPDATE OF r SKIP LOCKED;

-- name: RecordVendorCreated :exec
UPDATE document_requests
SET vendor_request_id = @vendor_request_id, vendor_state = 'created', vendor_attempts = vendor_attempts + 1,
    vendor_error = NULL, vendor_down_since = NULL, deadline = @deadline, next_reminder_at = @next_reminder_at
WHERE id = @id;

-- name: RecordVendorUnreachable :exec
UPDATE document_requests
SET vendor_state = 'unreachable', vendor_attempts = vendor_attempts + 1, next_vendor_attempt_at = @next_attempt_at,
    vendor_error = @vendor_error, vendor_down_since = coalesce(vendor_down_since, @now)
WHERE id = @id;

-- name: RecordVendorReachable :exec
-- The vendor answered again: the deadline and next reminder move by the time it was down.
UPDATE document_requests
SET vendor_state = 'created', vendor_error = NULL, vendor_down_since = NULL,
    deadline = @deadline, next_reminder_at = @next_reminder_at
WHERE id = @id;

-- name: RequestsAwaitingResults :many
SELECT r.* FROM document_requests r JOIN cases c ON c.id = r.id
WHERE r.vendor_request_id IS NOT NULL AND c.status = 'requested'
ORDER BY r.requested_at
LIMIT 200;

-- name: DueReminders :many
SELECT r.* FROM document_requests r JOIN cases c ON c.id = r.id
WHERE c.status = 'requested' AND r.vendor_state = 'created' AND r.next_reminder_at <= @now AND r.deadline > @now
FOR UPDATE OF r SKIP LOCKED;

-- name: RecordReminderDrafted :exec
UPDATE document_requests
SET reminders_drafted = reminders_drafted + 1, next_reminder_at = @next_reminder_at
WHERE id = @id;

-- name: DueExpiries :many
SELECT r.* FROM document_requests r JOIN cases c ON c.id = r.id
WHERE c.status = 'requested' AND r.vendor_state = 'created' AND r.deadline <= @now
FOR UPDATE OF r SKIP LOCKED;

-- name: RecordOverdueCase :exec
UPDATE document_requests SET overdue_case_id = @overdue_case_id WHERE id = @id;

-- name: CurrentMessageTemplates :many
SELECT DISTINCT ON (template) * FROM message_template_versions ORDER BY template, version DESC;

-- name: ListMessageTemplateVersions :many
SELECT * FROM message_template_versions ORDER BY template, version DESC;

-- name: InsertMessageTemplateVersion :one
INSERT INTO message_template_versions (template, version, subject, body, note, published_by, published_at)
VALUES ($1, $2, $3, $4, $5, $6, $7) RETURNING *;

-- name: InsertOutboundMessage :one
INSERT INTO outbound_messages (id, case_id, customer_id, kind, template, template_version, subject, body,
    drafted_by, drafted_at, idempotency_key, state)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'draft') RETURNING *;

-- name: ListCaseMessages :many
SELECT * FROM outbound_messages WHERE case_id = $1 ORDER BY drafted_at, id;

-- name: GetOutboundMessageForUpdate :one
SELECT * FROM outbound_messages WHERE id = $1 FOR UPDATE;

-- name: StartSendingMessage :exec
UPDATE outbound_messages SET state = 'sending', sent_by = @sent_by, final_body = @final_body, last_error = NULL
WHERE id = @id;

-- name: RecordMessageSent :exec
UPDATE outbound_messages SET state = 'sent', sent_at = @sent_at, helpdesk_ticket_id = @helpdesk_ticket_id
WHERE id = @id;

-- name: RecordMessageFailed :exec
UPDATE outbound_messages SET state = 'failed', last_error = @last_error WHERE id = @id;

-- name: DiscardMessage :exec
UPDATE outbound_messages SET state = 'discarded', discarded_by = @discarded_by WHERE id = @id;

-- name: SimKYCRequestByKey :one
SELECT * FROM sim_kyc_requests WHERE idempotency_key = $1;

-- name: SimKYCInsertRequest :exec
INSERT INTO sim_kyc_requests (vendor_request_id, idempotency_key, customer_id, kinds, created_at)
VALUES ($1, $2, $3, $4, $5);

-- name: SimKYCRequest :one
SELECT * FROM sim_kyc_requests WHERE vendor_request_id = $1;

-- name: SimKYCRequestsForCustomer :many
SELECT * FROM sim_kyc_requests WHERE customer_id = $1 ORDER BY created_at DESC;

-- name: SimKYCListRequests :many
SELECT * FROM sim_kyc_requests ORDER BY created_at DESC LIMIT 20;

-- name: SimKYCInsertDocument :exec
INSERT INTO sim_kyc_documents (document_ref, vendor_request_id, customer_id, kind, result, findings, uploaded_at)
VALUES ($1, $2, $3, $4, $5, $6, $7);

-- name: SimKYCDocuments :many
SELECT * FROM sim_kyc_documents WHERE vendor_request_id = $1 ORDER BY uploaded_at;

-- name: SimKYCDocument :one
SELECT * FROM sim_kyc_documents WHERE document_ref = $1;

-- name: SimHelpdeskTicketByKey :one
SELECT * FROM sim_helpdesk_tickets WHERE idempotency_key = $1;

-- name: SimHelpdeskInsertTicket :exec
INSERT INTO sim_helpdesk_tickets (ticket_id, idempotency_key, customer_id, subject, body, created_at)
VALUES ($1, $2, $3, $4, $5, $6);

-- name: SimHelpdeskTickets :many
SELECT * FROM sim_helpdesk_tickets ORDER BY created_at DESC LIMIT 20;
