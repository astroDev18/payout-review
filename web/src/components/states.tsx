// What a screen shows instead of a blank page: nothing yet, loading, refused, or broken.
import { AlertTriangle, Inbox, ShieldOff } from 'lucide-react'
import type { ReactNode } from 'react'
import { ApiError } from '@/api/client'
import { Skeleton } from '@/components/ui/skeleton'

function Panel({ icon, title, children }: { icon: ReactNode; title: string; children?: ReactNode }) {
  return (
    <div className="flex flex-col items-center justify-center gap-2 px-6 py-16 text-center">
      <div className="text-subtle">{icon}</div>
      <p className="text-sm font-medium">{title}</p>
      {children && <div className="max-w-md text-sm text-muted-foreground">{children}</div>}
    </div>
  )
}

export function EmptyState({ title, children }: { title: string; children?: ReactNode }) {
  return <Panel icon={<Inbox className="size-6" aria-hidden />} title={title}>{children}</Panel>
}

export function ErrorState({ error }: { error: unknown }) {
  if (error instanceof ApiError && error.status === 403) {
    return (
      <Panel icon={<ShieldOff className="size-6" aria-hidden />} title="Your role can't see this">
        Ask an ops admin if you need access. Each role sees only what its work needs.
      </Panel>
    )
  }
  const traceId = error instanceof ApiError ? error.traceId : null
  return (
    <Panel icon={<AlertTriangle className="size-6" aria-hidden />} title="Something went wrong loading this">
      {error instanceof Error ? error.message : 'Unknown error.'}
      {traceId && <p className="mt-2 text-xs">Trace ID for support: <code>{traceId}</code></p>}
    </Panel>
  )
}

export function SkeletonRows({ rows = 6 }: { rows?: number }) {
  return (
    <div className="flex flex-col gap-3 p-5" aria-busy="true" aria-label="Loading">
      {Array.from({ length: rows }, (_, i) => <Skeleton key={i} className="h-8 w-full" />)}
    </div>
  )
}
