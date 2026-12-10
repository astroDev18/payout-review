// Fails when a colour or an arbitrary Tailwind value is written outside src/index.css, so every
// screen uses the tokens in STYLE.md and screens can't drift apart.
import { readFileSync, readdirSync, statSync } from 'node:fs'
import { join } from 'node:path'

const rules = [
  { name: 'hex colour', pattern: /#[0-9a-fA-F]{3,8}\b/ },
  { name: 'colour function', pattern: /\b(rgb|rgba|hsl|hsla|oklch)\(/ },
  { name: 'arbitrary Tailwind value', pattern: /\b[a-z-]+-\[[^\]]+\]/ },
  { name: 'inline style', pattern: /style=\{\{/ },
]
// Generated or vendored files that are not ours to style.
const skip = ['src/index.css', 'src/api/schema.ts', 'src/components/ui/']

const files = []
const walk = (dir) => {
  for (const name of readdirSync(dir)) {
    const path = join(dir, name)
    if (statSync(path).isDirectory()) walk(path)
    else if (/\.(tsx?|css)$/.test(name)) files.push(path)
  }
}
walk('src')

let failures = 0
for (const file of files.filter((f) => !skip.some((s) => f.startsWith(s)))) {
  readFileSync(file, 'utf8').split('\n').forEach((line, i) => {
    for (const rule of rules) {
      if (rule.pattern.test(line)) {
        console.error(`${file}:${i + 1}: ${rule.name}: ${line.trim()}`)
        failures++
      }
    }
  })
}
if (failures) {
  console.error(`\n${failures} value(s) outside the tokens. Use the names in STYLE.md.`)
  process.exit(1)
}
console.log(`tokens: ${files.length} files clean`)
