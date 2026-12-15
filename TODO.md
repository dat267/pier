# TODO

Reproduced, unresolved findings go here, each with its reproduction, why it is not
fixed, and the tests that must stay green; the file is empty when none are open.

## Frontmatter accepts YAML anchors, aliases and tags the reference handles

**Reproduce.** `coding.ParseFrontmatter` is a hand-written parser standing in for
the real `yaml` package (`utils/frontmatter.ts:32`). Diff it against
`require("yaml").parse` from `./pi/node_modules` on the block alone:

| block | reference | pier |
| --- | --- | --- |
| `a: &x v` | `{a: "v"}` | `{a: "&x v"}` |
| `a: &x v\nb: *x` | `{a: "v", b: "v"}` | `{a: "&x v", b: "*x"}` |
| `a: *x` | throws `Unresolved alias` | `{a: "*x"}`, no `Err` |
| `a: !!str 1` | `{a: "1"}` | `{a: "!!str 1"}` |

The alias row is the correctness one: an unresolvable alias must reject the file
with a warning, as D712's duplicate-key row does, and pier loads it.

**Why it is not fixed here.** Reproducing anchors, aliases and tags means
implementing them or taking a YAML dependency, and this module has none
(`go.mod` has no yaml package). No skill, template or theme in the tree or in the
user's `~/.pi/agent/skills` uses any of the three, and the fields pier reads from
frontmatter are `name`, `description` and the template's own keys, so a literal
`&x` in a description is visible but inert. Tab indentation was the one shape
that *silently changed a value* and is fixed (D741).

**Tests that must stay green.**
`TestParseFrontmatterRejectsTabIndentation`,
`TestParseFrontmatterReportsADuplicateKey`, `TestParseFrontmatterSubset`,
`TestParseFrontmatterTrimsJavaScriptWhitespaceFromBody`.
