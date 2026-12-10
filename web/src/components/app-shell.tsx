import { useQuery, useQueryClient } from '@tanstack/react-query'
import { BookOpen, Bot, CandlestickChart, Scale, FileCheck2, BookOpenCheck, Siren, Activity, Gauge, UserCog, FlaskConical, ChevronDown, GraduationCap, Inbox, Layers, Plug, Cable, Search, SlidersHorizontal, KeyRound, LogOut, type LucideIcon } from 'lucide-react'
import { useEffect, useState } from 'react'
import { NavLink, Outlet, useLocation, useNavigate } from 'react-router'
import { api, currentUser, DEMO_USERS, isDemo, signOut, switchUser, type CaseSummary } from '@/api/client'
import type { components } from '@/api/schema'
import { Kbd } from '@/components/status'
import { openTour, TourBar, useTour } from '@/components/tour'
import { Button } from '@/components/ui/button'
import {
  CommandDialog, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList,
} from '@/components/ui/command'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuGroup, DropdownMenuItem, DropdownMenuLabel,
  DropdownMenuSeparator, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { caseTypeWord, usd } from '@/lib/format'
import { cn } from '@/lib/utils'

type NavItem = { to: string; label: string; icon: LucideIcon; end?: boolean; count?: number; activeOn?: string }

// Below 1280 px the sidebar collapses to icons, so the case page keeps room for its decision panel.
// Sections appear as their pages are built (Processors and Monitor arrive with steps 5 and 6),
// so nothing in the sidebar leads nowhere.
function useSections(): { label: string; items: NavItem[] }[] {
  const user = currentUser()
  // The same counts the queue's cards use (one shared query), never the cases themselves.
  const { data } = useQuery({
    queryKey: ['cases', 'overview', 'all'],
    queryFn: () => api<components['schemas']['CaseOverview']>('GET', '/cases/overview'),
    enabled: user.role !== '',
    retry: false,
  })
  const forYou = data?.mine ?? 0
  // Organization pages show to the roles that may open them: rules to ops and compliance,
  // procedures to those plus reviewers, who see them on every case anyway.
  const organization: NavItem[] = [
    ...(user.role === 'ops_admin' || user.role === 'finance_compliance'
      ? [{ to: '/settings/rules', label: 'Rules', icon: SlidersHorizontal }] : []),
    ...(user.role !== 'support'
      ? [{ to: '/settings/procedures', label: 'Procedures', icon: BookOpenCheck }] : []),
    ...(user.role === 'ops_admin' || user.role === 'finance_compliance'
      ? [{ to: '/settings/alert-severity', label: 'Alert severity', icon: Gauge }] : []),
    ...(user.role !== 'support'
      ? [{ to: '/settings/trade-rules', label: 'Trade rules', icon: Scale }] : []),
    ...(user.role === 'ops_admin' || user.role === 'reviewer'
      ? [{ to: '/settings/processors', label: 'Processors', icon: Plug }] : []),
    ...(user.role === 'ops_admin'
      ? [{ to: '/settings/accounts', label: 'Accounts', icon: KeyRound }] : []),
  ]
  // Ops-only pages about how the service is running, kept apart from the work itself.
  // The backtest is ops-only: it reads every customer's history.
  const monitor: NavItem[] = user.role === 'ops_admin' ? [
    { to: '/integrations', label: 'Integrations', icon: Cable },
    { to: '/alert-intake', label: 'Alert intake', icon: Activity },
    { to: '/agent', label: 'Agent', icon: Bot },
    { to: '/backtest', label: 'Backtest', icon: FlaskConical },
  ] : []
  return [
    {
      label: 'Work',
      items: [
        { to: '/', label: 'Queue', icon: Inbox, end: true, count: forYou || undefined, activeOn: '/cases' },
        { to: '/all', label: 'All cases', icon: Layers },
        ...(user.role !== 'support' ? [{ to: '/alerts', label: 'Alerts', icon: Siren }] : []),
        ...(user.role !== 'support' ? [{ to: '/trade-reviews', label: 'Trade reviews', icon: CandlestickChart }] : []),
        ...(user.role !== 'support' ? [{ to: '/documents', label: 'Documents', icon: FileCheck2, activeOn: '/document-tasks' }] : []),
        ...(user.role !== 'support' ? [{ to: '/account-actions', label: 'Account actions', icon: UserCog, activeOn: '/write-back-failures' }] : []),
      ],
    },
    ...(monitor.length ? [{ label: 'Monitor', items: monitor }] : []),
    ...(organization.length ? [{ label: 'Settings', items: organization }] : []),
  ]
}

export function AppShell() {
  const [paletteOpen, setPaletteOpen] = useState(false)
  // The tutorial switches roles; subscribing here re-renders the whole shell when it does.
  const tour = useTour()
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === 'k') {
        event.preventDefault()
        setPaletteOpen((open) => !open)
      }
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [])

  return (
    <div className="flex min-h-screen">
      <Sidebar onSearch={() => setPaletteOpen(true)} />
      <div className="flex min-w-0 flex-1 flex-col">
        <header className="flex h-14 items-center justify-end gap-2 px-8 print:hidden">
          {isDemo() && !tour.open && (
            <Button variant="ghost" size="sm" onClick={openTour}>
              <GraduationCap className="size-4" aria-hidden /> Tutorial
            </Button>
          )}
          <Button variant="ghost" size="sm" render={<a href="/openapi.yaml" target="_blank" rel="noreferrer" />}>
            <BookOpen className="size-4" aria-hidden /> Resources
          </Button>
          <UserMenu />
        </header>
        <main className="mx-auto w-full max-w-7xl flex-1 px-8 pb-10">
          <TourBar />
          <Outlet />
        </main>
      </div>
      <CasePalette open={paletteOpen} onOpenChange={setPaletteOpen} />
    </div>
  )
}

function Sidebar({ onSearch }: { onSearch: () => void }) {
  const location = useLocation()
  const sections = useSections()
  return (
    <aside className="sticky top-0 flex h-screen w-16 shrink-0 flex-col gap-6 border-r bg-tint px-3 py-5 xl:w-70 xl:px-4 print:hidden">
      <div className="flex items-center gap-2.5 px-2">
        <a href="/" className="flex items-center gap-2.5" title="About this demo">
          <span className="flex size-8 items-center justify-center rounded-sm border-2 border-stamp font-display text-base font-bold text-stamp">P</span>
          <span className="hidden font-display text-lg font-semibold tracking-tight xl:inline">Payout Review</span>
        </a>
      </div>

      <div className="flex flex-col gap-2">
        <div className="hidden border-y border-dashed px-2 py-2.5 xl:block">
          <p className="font-mono text-xs tracking-widest text-muted-foreground uppercase">Operator</p>
          <p className="mt-0.5 text-sm font-medium">Demo operator <span className="font-normal text-muted-foreground">· synthetic data</span></p>
        </div>
        <Button variant="outline" size="sm" className="justify-start text-muted-foreground" onClick={onSearch}>
          <Search className="size-4" aria-hidden />
          <span className="sr-only xl:not-sr-only">Find a case…</span>
          <span className="ml-auto hidden xl:inline"><Kbd>⌘K</Kbd></span>
        </Button>
      </div>

      <nav className="flex flex-col gap-5" aria-label="Main">
        {sections.map((section) => (
          <div key={section.label} className="flex flex-col gap-1">
            <p className="hidden px-2 font-mono text-xs tracking-widest text-muted-foreground uppercase xl:block">{section.label}</p>
            {section.items.map((item) => (
              <NavLink
                key={item.to}
                to={item.to}
                end={item.end}
                title={item.label}
                className={({ isActive }) => cn(
                  'flex items-center gap-2.5 rounded-md px-2 py-1.5 text-sm font-medium transition-colors focus-visible:outline-2 focus-visible:outline-ring',
                  isActive || (item.activeOn && location.pathname.startsWith(item.activeOn))
                    ? 'bg-brand-soft text-brand-ink shadow-inset-ink'
                    : 'text-muted-foreground hover:bg-muted hover:text-foreground',
                )}
              >
                <item.icon className="size-4 shrink-0" aria-hidden />
                <span className="sr-only xl:not-sr-only">{item.label}</span>
                {item.count !== undefined && (
                  <span className="ml-auto hidden rounded-md xl:inline bg-attention-soft px-1.5 text-xs font-semibold text-attention-ink" aria-label={`${item.count} for you`}>
                    {item.count}
                  </span>
                )}
              </NavLink>
            ))}
          </div>
        ))}
      </nav>
    </aside>
  )
}

// In the demo, a switcher stands in for signing in, so each role's screens can be seen. Anywhere
// else, who is signed in, and sign out.
function UserMenu() {
  const user = currentUser()
  const queryClient = useQueryClient()
  const navigate = useNavigate()
  if (!isDemo()) {
    return (
      <DropdownMenu>
        <DropdownMenuTrigger render={<Button variant="ghost" size="sm" className="gap-2" />}>
          <span className="text-sm">{user.label}</span>
          <ChevronDown className="size-4 text-subtle" aria-hidden />
        </DropdownMenuTrigger>
        <DropdownMenuContent align="end" className="w-56">
          <DropdownMenuLabel>{user.role.replace('_', ' ')}</DropdownMenuLabel>
          <DropdownMenuSeparator />
          <DropdownMenuItem onClick={() => void signOut()}><LogOut className="size-4" aria-hidden /> Sign out</DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
    )
  }
  const choose = (id: string) => {
    switchUser(id)
    queryClient.clear()
    navigate('/')
  }
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button variant="ghost" size="sm" className="gap-2" />}>
        <span className="flex size-7 items-center justify-center rounded-full bg-primary text-xs font-semibold text-primary-foreground">
          {user.label.split(' ').map((w) => w[0]).join('')}
        </span>
        <span className="text-sm">{user.label}</span>
        <ChevronDown className="size-4 text-subtle" aria-hidden />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="w-56">
        <DropdownMenuGroup>
          <DropdownMenuLabel>View as (demo)</DropdownMenuLabel>
          {DEMO_USERS.map((u) => (
            <DropdownMenuItem key={u.id} onClick={() => choose(u.id)}>
              <span className={cn(u.id === user.id && 'font-semibold')}>{u.label}</span>
            </DropdownMenuItem>
          ))}
        </DropdownMenuGroup>
        <DropdownMenuSeparator />
        <DropdownMenuItem onClick={() => window.location.assign('/demo/')}>Open the demo console</DropdownMenuItem>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

function CasePalette({ open, onOpenChange }: { open: boolean; onOpenChange: (open: boolean) => void }) {
  const navigate = useNavigate()
  // Only the pages this role may open, so nothing here leads to a refusal.
  const pages = useSections().flatMap((section) => section.items)
  const { data } = useQuery({
    queryKey: ['cases', 'palette'],
    queryFn: () => api<CaseSummary[]>('GET', '/cases?view=open&limit=100'),
    enabled: open,
  })
  const go = (path: string) => {
    onOpenChange(false)
    navigate(path)
  }
  return (
    <CommandDialog open={open} onOpenChange={onOpenChange} title="Find a case" description="Search by reference, customer or type">
      <CommandInput placeholder="Reference, customer or case type…" />
      <CommandList>
        <CommandEmpty>No matching case.</CommandEmpty>
        <CommandGroup heading="Go to">
          {pages.map((p) => <CommandItem key={p.to} onSelect={() => go(p.to)}>{p.label}</CommandItem>)}
        </CommandGroup>
        <CommandGroup heading="Cases">
          {(data ?? []).map((c) => (
            <CommandItem key={c.id} value={`${c.external_reference ?? c.id} ${c.customer_id} ${c.case_type}`} onSelect={() => go(`/cases/${c.id}`)}>
              <span className="font-medium">{c.external_reference ?? caseTypeWord(c.case_type)}</span>
              <span className="text-muted-foreground">{c.customer_id}</span>
              <span className="ml-auto text-muted-foreground">{usd(c.amount_cents)}</span>
            </CommandItem>
          ))}
        </CommandGroup>
      </CommandList>
    </CommandDialog>
  )
}
