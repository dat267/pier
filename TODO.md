# TODO

Reproduced, unresolved findings go here, each with its reproduction, why it is not
fixed, and the tests that must stay green; the file is empty when none are open.

## The extension provider fixture is 37 models behind the installed sources

**Reproduce.** Run the command in `ai/providers/testdata/extensions/README.md`
(its `$1` fix landed with this entry) in a scratch directory, then diff its
`catalog.json` against the committed one. It now runs, and generates 28077 bytes
against the committed 17909. `TestExtensionCatalogMatchesTheSources` then fails
with `hyper: model "deepseek-v4.1-flash-1017" missing` and 13 more, and 24 more
under `commandcode`.

**Why it is not fixed here.** The fixture's authority is the user's own
`~/.pi/agent/extensions/providers`, not `./pi`, so the update replaces the
provider catalog the user is offered: 11 Hyper models become 19, 25 Command Code
models become 45. That is a feature change to the port's model list, and picking
it is the user's decision, not a maintenance fix. Nothing is silently wrong
today: every port model still exists in the sources, and none has since drifted
into the excluded set.

**Tests that must stay green.**
`TestExtensionCatalogMatchesTheSources`,
`TestExtensionProvidersRegistered`, `TestHyperCatalog`, `TestCommandCodeCatalog`,
`TestExtensionProviderCompatMatchesTheExtensionCatalog`.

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

## `openrouter-images` still uses the pre-v1.8.0 chat-completions shape

**Reproduce.** `node --experimental-strip-types ai/testdata/openrouter-images/generate.mjs ./pi > /tmp/oi.json`
fails with `Provider returned no images` under the v1.10.0 pin. The reference
replaced the implementation with `POST {baseUrl}/images` (`c80b089fb`,
`api/openrouter-images.ts`): the request sends `{model, prompt, response_format:
"b64_json", aspect_ratio?, resolution?, input_references?}` and the response is
`{data:[{b64_json, media_type?}]}`. Pier posts to `/chat/completions` with
`messages` and reads `choices[].message.images[]` (`ai/openrouter_images.go:22,
350`), so the generator cannot run, and `TestOpenRouterImagesWireMatchesUpstream` still
passes only because it compares against the committed v1.7.0 fixture. Regenerating
that fixture is the first step of the port and will fail until it lands.

**Why it is not fixed here.** This is a feature port, not a maintenance fix: a new
request builder, a new response parser, a rewritten fixture and 467 lines of
existing code replaced. The pin bump is otherwise complete and verified, and
leaving the image path on the old shape is visible only to an OpenRouter image
request, which no test exercises at runtime.

The committed `ai/image_catalog.json` is behind the pin for the same reason and
belongs to the same step: regenerating it with `scripts/gen_image_catalog.py`
against `./pi` offers 10 more OpenRouter image models, drops 4 that upstream
removed, and renames their `api` from `openrouter-images` to
`openrouter-chat-images`, which is why the file stays out of `just goldens`
until the port lands.

**Tests that must stay green.** `TestOpenRouterImagesWireMatchesUpstream` stays
green today because it compares the committed v1.7.0 fixture; it and the fixture
must move together with the port.
