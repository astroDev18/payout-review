// The four fixed fields of a written procedure, in the order reviewers read them.
export const PROCEDURE_FIELDS = [
  { key: 'verify', label: 'Verify' },
  { key: 'where_to_look', label: 'Where to look' },
  { key: 'what_to_do', label: 'What to do' },
  { key: 'escalate_when', label: 'Escalate when' },
] as const
