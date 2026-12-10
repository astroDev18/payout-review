# Style guide

The product is used all day by risk analysts, and judged by risk leads in a demo. It should
look calm, dense and certain. Every value below is a token in `src/index.css`; nothing else
is allowed (`npm run lint:tokens` enforces it).

## Look
- **Page:** warm paper (`bg-background`), shared with the landing page; no gradients. **Cards:** a lighter sheet (`bg-card`), 1 px `border`, `rounded-xl` (8 px), `shadow-sm`.
- **Shell:** a left sidebar on `bg-tint` (280 px, icons only below 1280 px) with the stamp-style P mark and mono uppercase section labels; the active item is `bg-brand-soft text-brand-ink` with an ink bar on its left edge (`shadow-inset-ink`).
- **Density:** queue, case detail and audit stay compact. The airy style is for the shell, settings, policies, procedures, adapters, backtest and ops pages.
- **Type:** Inter for everything people read at work. Page titles (`h1`) are set in the Fraunces serif (`text-3xl`, from `index.css`); small labels and IDs may use the mono (`font-mono`, JetBrains Mono). `text-sm` (14 px) for body and table text, `text-xs` (12 px) for meta and pills. Weights: 400 body, 500 labels, 600 headings and numbers. Tabular numbers are on everywhere.
- **Spacing:** Tailwind's 4 px scale only. Card padding `p-5`, gaps between cards `gap-4`, table cells `px-3 py-2`.
- **Radius:** `rounded-md` (6 px) for controls and pills, `rounded-xl` (8 px) for cards. Squarer than a typical SaaS app, like paper.

## Colour means something
| Token | Meaning | Use |
|---|---|---|
| `foreground` | Near-black | Text |
| `primary`, `brand` / `-soft` / `-ink` | Ink (near-black) on paper | The one primary action per screen and the active nav item. **Never a status or a decision** |
| `muted-foreground` | Secondary text | Details under a title, table meta |
| `subtle` | Tertiary | Icons and hints only, never sentences |
| `success` / `-soft` / `-ink` | Clear, done, approve | The Approve button (always green, never ink), "Clear" pills, handled rows |
| `attention` / `-soft` / `-ink` | **A person is needed** | "For you" pills, held cases, unclaimed SLA risk |
| `ring` | Vermilion, the one accent | Focus rings only in the app; the stamp on the landing page |
| `danger` / `-soft` / `-ink` | Blocked or failed | Hard stops (with a lock icon), reject, errors |

Amber is only ever "needs a person". Red is only ever "blocked or failed". Never use colour alone: every status also has a word and, where useful, an icon.

## Status pills
`rounded-md px-2 py-0.5 text-xs font-medium`: soft background + ink text. Approve → success, Hold → attention, Reject/Blocked → danger, neutral states → `bg-muted text-muted-foreground`.

## Layout rules
- One primary action per screen (filled). Everything else is outline or ghost.
- Tables: sticky header, row hover `bg-muted`, the selected row has a left accent bar, arrow keys move, Enter opens.
- Evidence and actions: content on the left, a sticky side panel on the right for the decision.
- Keyboard shortcut hints appear on the buttons they trigger (`<Kbd>`).
- Every screen has empty, loading (skeleton rows), error (with the trace ID) and no-permission states.

## Words
Short and plain. No internal codes on screen: reason codes are shown as their sentence, statuses as words ("On hold", not `on_hold`). Numbers carry units. Times are relative ("2h ago") with the exact time on hover.

## Components
shadcn/ui (Base UI primitives) in `src/components/ui`, icons from lucide. Use these before writing anything custom. Never copy another product's logo or wording.
