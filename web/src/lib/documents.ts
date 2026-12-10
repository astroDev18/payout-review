// How document requests read on every screen: the documents in words, who the request waits on,
// and the customer messages a person sends.
import type { components } from '@/api/schema'

export type DocumentRequest = components['schemas']['DocumentRequest']
export type DocumentQueue = components['schemas']['DocumentQueue']
export type DocumentRequestPage = components['schemas']['DocumentRequestPage']
export type DocumentItem = components['schemas']['DocumentItem']
export type DocumentCheckLine = components['schemas']['DocumentCheckLine']
export type OutboundMessage = components['schemas']['OutboundMessage']
export type DocumentRequested = components['schemas']['DocumentRequested']
export type DocumentResolvedPage = components['schemas']['DocumentResolvedPage']
export type DocumentTask = components['schemas']['DocumentTask']
export type DocumentLink = components['schemas']['DocumentLink']
export type MessageTemplate = components['schemas']['MessageTemplate']
export type MessageTemplates = components['schemas']['MessageTemplates']

export const KIND_OPTIONS = [
  { value: 'photo_id', label: 'Photo ID' },
  { value: 'selfie', label: 'Selfie' },
  { value: 'proof_of_address', label: 'Proof of address' },
  { value: 'bank_statement', label: 'Bank statement' },
]
export const kindWord = (kind: string) => KIND_OPTIONS.find((k) => k.value === kind)?.label ?? kind

export const REASON_OPTIONS = [
  { value: 'restriction_review', label: 'Restriction review' },
  { value: 'kyc_refresh', label: 'KYC refresh' },
  { value: 'name_mismatch', label: 'Name mismatch' },
  { value: 'address_mismatch', label: 'Address mismatch' },
  { value: 'source_of_funds', label: 'Source of funds' },
]
export const reasonWord = (code: string) => REASON_OPTIONS.find((r) => r.value === code)?.label ?? code

export const WAITING_WORDS: Record<string, string> = {
  vendor: 'Waiting on vendor', customer: 'Waiting on customer', reviewer: 'Ready to review', nobody: 'Closed',
}

export const VENDOR_RESULT_WORDS: Record<string, string> = {
  passed: 'Vendor passed', failed: 'Vendor failed', wrong_document: 'Wrong document',
}

export const MESSAGE_WORDS: Record<string, string> = {
  request: 'Request', reminder: 'Reminder', follow_up: 'Follow-up',
}

export const TEMPLATE_WORDS: Record<string, string> = {
  document_request: 'Document request', document_reminder: 'Reminder', document_follow_up: 'Follow-up',
}
