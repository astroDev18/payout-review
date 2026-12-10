// A written procedure as four short lines: what to verify, where, what to do, when to escalate.
import type { Procedure } from '@/api/client'
import { PROCEDURE_FIELDS } from '@/lib/procedure'
import { cn } from '@/lib/utils'

export function ProcedureLines({ procedure, compact }: { procedure: Procedure; compact?: boolean }) {
  return (
    <dl className={cn('grid grid-cols-4 gap-x-3', compact ? 'gap-y-1 text-xs' : 'gap-y-2 text-sm')}>
      {PROCEDURE_FIELDS.map((f) => (
        <div key={f.key} className="contents">
          <dt className="text-muted-foreground">{f.label}</dt>
          <dd className="col-span-3">{procedure[f.key]}</dd>
        </div>
      ))}
      {!compact && procedure.source === 'sop_suggestion' && (
        <p className="col-span-4 mt-1 text-xs text-muted-foreground">Mapped from an SOP by {procedure.suggested_by}; confirmed by {procedure.published_by}.</p>
      )}
    </dl>
  )
}

