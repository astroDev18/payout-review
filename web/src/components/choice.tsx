import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { cn } from '@/lib/utils'

// A labelled single choice, with an empty placeholder until a person picks.
export function Choice({ value, options, onChange, label, placeholder = 'Choose…', className }: {
  value: string | undefined; options: { value: string; label: string }[]; onChange: (v: string) => void
  label: string; placeholder?: string; className?: string
}) {
  const items = [{ value: '', label: placeholder }, ...options]
  return (
    <Select value={value ?? ''} items={items} onValueChange={(v) => onChange((v as string | null) ?? '')}>
      <SelectTrigger size="sm" className={cn('w-full', className)} aria-label={label}><SelectValue /></SelectTrigger>
      <SelectContent>
        {options.map((o) => <SelectItem key={o.value} value={o.value}>{o.label}</SelectItem>)}
      </SelectContent>
    </Select>
  )
}
