# The Go port of pi (module github.com/dat267/pier).
#
# The CLI is the module root (a thin main.go) over the cmd package, so
# `go build .` and `go install .` both work — `install` wraps the latter.
#
# `just --list` shows the recipes; the default is `build`.

set shell := ["bash", "-euo", "pipefail", "-c"]

module := "github.com/dat267/pier"
bin := "bin/pier"

# The CLI prints this for --version, so a local build names the commit it came from
# (`git describe`; the port carries no tags, so that is the short SHA) instead of the
# source default 0.0.0, which cannot answer "which build am I running?". VERSION
# overrides it as before: `just VERSION=1.2.3 install`. A checkout without git (a
# tarball) yields an empty version and falls back to the source default, and the
# release workflow passes its own (release.yml stamps the tag or the SHA).
VERSION := env_var_or_default("VERSION", `git describe --tags --always --dirty 2>/dev/null || true`)

# Pure Go: the port has no cgo source, and the release workflow builds the same
# way (GOOS=android CGO_ENABLED=0). The race detector still needs cgo tooling.
ldflags := "-trimpath -ldflags \"-s -w" + (if VERSION == "" { "" } else { " -X " + module + "/coding.Version=" + VERSION }) + "\""

# Build bin/pier.
build:
	@mkdir -p bin
	CGO_ENABLED=0 go build {{ldflags}} -o {{bin}} .
	@echo "built {{bin}}"

# The Unix variant uses the global bash shell; the Windows variant is
# PowerShell, so install works there without a POSIX shell on PATH.
#
# Install the CLI into GOBIN (or GOPATH/bin) and warn if that is not on PATH.
[unix]
install:
	#!/usr/bin/env bash
	set -euo pipefail
	CGO_ENABLED=0 go install {{ldflags}} .
	dir="$(go env GOBIN)"
	if [[ -z "$dir" ]]; then dir="$(go env GOPATH)/bin"; fi
	echo "installed $dir/pier"
	case ":$PATH:" in *":$dir:"*) ;; *) echo "note: $dir is not on PATH" ;; esac

[windows]
install:
	#!powershell
	$ErrorActionPreference = "Stop"
	$env:CGO_ENABLED = "0"
	$ld = "-s -w"
	$version = '{{VERSION}}'
	if ($version) { $ld = "$ld -X github.com/dat267/pier/coding.Version=$version" }
	$goArgs = @("install", "-trimpath", "-ldflags", $ld, ".")
	& go @goArgs
	$dir = (& go env GOBIN | Out-String).Trim()
	if (-not $dir) { $dir = Join-Path ((& go env GOPATH | Out-String).Trim()) "bin" }
	Write-Output ("installed " + (Join-Path $dir "pier.exe"))
	$target = $dir.TrimEnd('\', '/')
	$onPath = $false
	foreach ($entry in ($env:PATH -split ';')) {
		if ($entry.Trim().TrimEnd('\', '/') -ieq $target) { $onPath = $true; break }
	}
	if (-not $onPath) { Write-Output ("note: " + $dir + " is not on PATH") }

# Run the test suite (the local gate; CI adds -race -count=2). On failure the
# whole `--- FAIL:` block is reprinted after the run, so an intermittent failure
# names its test without a rerun: TODO.md recorded a `./coding` failure twice
# without a name and 38 later runs passed.
test:
	#!/usr/bin/env bash
	set -uo pipefail
	log=$(mktemp)
	trap 'rm -f "$log"' EXIT
	status=0
	go test -count=1 ./... 2>&1 | tee "$log" || status=$?
	if [ "$status" -ne 0 ]; then
		echo
		echo "--- failing blocks ---"
		awk '/^--- FAIL:/{keep=1} /^(ok|FAIL|PASS)[[:space:]]/{keep=0} keep' "$log"
	fi
	exit "$status"

# Run the test suite under the race detector (requires cgo, unavailable on android/arm64). CI runs this.
test-race:
	go test -race ./...

# Race-test the most concurrent packages shuffled, on one CPU and on four.
test-stress:
	go test -race -count=2 -cpu=1,4 -shuffle=on -timeout 900s ./agent ./coding ./coding/interactive ./mcp

# A test that fails only on its own depends on state an earlier test left
# (the active theme, a package default).
# Run every test alone in a fresh process, twice.
test-isolated:
	COUNT=2 scripts/test_isolated.sh

# Rewrite the test-file manifest (internal/docscheck/testfiles.txt) after adding,
# merging or deleting a *_test.go file. Run it with no argument for the inventory.
testfiles:
	scripts/test_inventory.sh --write

# Report formatting differences.
fmt:
	#!/usr/bin/env bash
	set -euo pipefail
	# The toolchain's gofmt, not one on PATH that may predate its syntax.
	out="$("$(go env GOROOT)/bin/gofmt" -l .)"
	if [[ -n "$out" ]]; then echo "$out"; exit 1; fi

# Run go vet.
vet:
	go vet ./...

# Report the toolchain's suggested fixes (modernizers and API migrations).
fix:
	go fix -diff ./...

# Report go.mod/go.sum drift (a missing or unused requirement).
tidy:
	go mod tidy -diff

# What CI runs, minus -race (the test and cross-build jobs). The tests include
# internal/docscheck, which keeps DECISIONS.md and the other root docs consistent.
check: fmt tidy vet fix test

# Cross-build and cross-vet every OS the port targets (mirrors the CI matrix).
cross:
	#!/usr/bin/env bash
	set -euo pipefail
	for pair in windows/amd64 windows/arm64 darwin/arm64 darwin/amd64 linux/arm64 \
		android/arm64; do
		echo "$pair"
		CGO_ENABLED=0 GOOS="${pair%/*}" GOARCH="${pair#*/}" go build ./...
		CGO_ENABLED=0 GOOS="${pair%/*}" GOARCH="${pair#*/}" go vet ./...
	done

# Remove build output.
clean:
	rm -rf bin

# The reference checkout is only as useful as the tags it holds: a diff against "the
# latest pi" reads them, and a checkout at the wrong tag silently answers the wrong
# question. The pin itself is in AGENTS.md; these read and check that state.
# Fetch upstream tags into ./pi without moving it off the pinned tag.
reference-fetch:
	git -C pi fetch --tags --quiet origin
	@echo "fetched upstream tags into pi"

# Clone the pinned reference into ./pi (gitignored) when it is missing or elsewhere.
fetch-reference:
	#!/usr/bin/env bash
	set -euo pipefail

	line="$(grep -m1 'upstream implementation (v' AGENTS.md)"
	tag="$(sed -n 's/.*upstream implementation (\(v[0-9.]*\),.*/\1/p' <<<"$line")"
	pin="$(sed -n 's/.*`\([0-9a-f]*\)`.*/\1/p' <<<"$line")"
	legacy="$(sed -n 's/.*LEGACY_COMMIT = "\([0-9a-f]\{40\}\)".*/\1/p' coding/interactive/testdata/golden-reference.mjs)"
	if [[ -z $tag || -z $pin || -z $legacy ]]; then
		echo "fetch-reference: no pin line in AGENTS.md or no LEGACY_COMMIT in the golden reference" >&2
		exit 1
	fi
	# The interactive easter fixtures render a component from before the pin, so the
	# clone needs that commit too. A shallow clone holds only the pin, and a short
	# id is not a ref the server fetches: ask for the full id, which GitHub serves
	# for a reachable commit.
	fetch_legacy() {
		if git -C pi cat-file -e "$legacy^{commit}" 2>/dev/null; then
			return 0
		fi
		git -C pi fetch --quiet --depth 1 origin "$legacy" || {
			echo "fetch-reference: cannot fetch legacy commit $legacy; the interactive goldens need it" >&2
			exit 1
		}
	}
	if [[ -d pi/.git ]] && [[ "$(git -C pi rev-parse HEAD)" == "$pin"* ]]; then
		fetch_legacy
		echo "fetch-reference: ./pi is at $tag"
		exit 0
	fi
	rm -rf pi
	git clone --quiet --depth 1 --branch "$tag" https://github.com/earendil-works/pi pi
	if [[ "$(git -C pi rev-parse HEAD)" != "$pin"* ]]; then
		echo "fetch-reference: cloned $tag is not $pin" >&2
		exit 1
	fi
	fetch_legacy
	echo "fetch-reference: cloned $tag"

# Reads local state only, so it works offline; `just reference-fetch` refreshes the
# tags it can see. It fails when the checkout is at another tag, because that is the
# state in which an "against upstream" review quietly becomes wrong.
# Check that ./pi is at the pin in AGENTS.md, and report upstream's drift.
reference:
	#!/usr/bin/env bash
	set -euo pipefail

	if [[ ! -d pi/.git ]]; then
		echo "reference: no ./pi checkout; clone it at the pin:" >&2
		echo "      git clone https://github.com/earendil-works/pi pi" >&2
		echo "      git -C pi checkout --detach <tag>   # the pin in AGENTS.md" >&2
		exit 1
	fi

	# "./pi is read-only and pinned to vX.Y.Z (`<commit>`)." Both halves come from
	# that one line, so a pin bump edits AGENTS.md and nothing here.
	pin_commit="$(sed -n 's/.*upstream implementation (v[0-9.]*, `\([0-9a-f]*\)`).*/\1/p' AGENTS.md | head -1)"
	pin_tag="$(sed -n 's/.*upstream implementation (\(v[0-9.]*\), `[0-9a-f]*`).*/\1/p' AGENTS.md | head -1)"
	if [[ -z "$pin_commit" || -z "$pin_tag" ]]; then
		echo "reference: no pi pin in AGENTS.md" >&2
		exit 1
	fi

	head_commit="$(git -C pi rev-parse HEAD)"
	at="$(git -C pi describe --tags --exact-match HEAD 2>/dev/null || git -C pi describe --tags --always HEAD)"
	echo "pin:      $pin_tag ($pin_commit), from AGENTS.md"
	echo "checkout: $at ($(git -C pi rev-parse --short HEAD))"

	latest="$(git -C pi tag --sort=-v:refname | head -1)"
	if [[ -n "$latest" && "$latest" != "$pin_tag" ]]; then
		behind="$(git -C pi rev-list --count "$pin_tag..$latest" 2>/dev/null || echo '?')"
		echo "upstream: $latest is $behind commit(s) past the pin; inspect with git log"
	fi

	if [[ "$head_commit" == "$pin_commit"* ]]; then
		echo "reference: ok, ./pi is at the pin"
		exit 0
	fi
	echo "reference: ./pi is at $at, not the pin $pin_tag" >&2
	echo "      check it out with: git -C pi checkout --detach $pin_tag" >&2
	exit 1

# A fixture with a golden.json is compared to that file on stdout. The rest run
# against the pin and must leave the tree unchanged; one that prints JSON is
# compared to its sibling fixture too. Generators resolve the reference's npm
# packages from ./pi, so no temporary install is needed.
#
# Verify every committed Node golden still regenerates from the pinned ./pi.
goldens:
	#!/usr/bin/env bash
	set -euo pipefail
	tmp="$(mktemp -d)"
	trap 'rm -rf "$tmp"' EXIT

	checked=0
	failed=0
	notcovered=""
	# Fixtures whose reference implementation changed shape and is not ported yet.
	# Their committed golden was generated from an older pin, so it cannot
	# regenerate; name the gap instead of failing every run or hand-editing it.
	# Removing the entry is the last step of the port (see TODO.md).
	unported="ai/testdata/openrouter-images/generate.mjs"
	while IFS= read -r gen; do
		if [[ " $unported " == *" $gen "* ]]; then
			notcovered+="$(dirname "$gen"):unported "
			continue
		fi
		golden="$(dirname "$gen")/golden.json"
		if [[ ! -f "$golden" ]]; then
			# A generator whose fixture has another name (fixtures.json,
			# cases.json) or is written in place: run it, then require the run to
			# leave the tree alone (in-place generators) or to print the committed
			# fixture (stdout generators).
			dir="$(dirname "$gen")"
			# Snapshot the tree so a generator that writes a fixture outside its own
			# directory is checked too, without one dirty file failing every later
			# generator.
			before="$(git status --porcelain)"
			if ! node --experimental-strip-types "$gen" >"$tmp/out" 2>"$tmp/err"; then
				# Cannot run offline (it needs an npm install of the reference's
				# own dependencies); name it instead of skipping silently.
				notcovered+="$dir "
				continue
			fi
			checked=$((checked + 1))
			if [[ "$before" != "$(git status --porcelain)" ]]; then
				echo "drift: $dir changed on regeneration" >&2
				failed=$((failed + 1))
				continue
			fi
			# A generator may keep its fixture elsewhere (the markdown corpus sits
			# beside the generator's directory), so a missing *.json is not an error.
			json="$(ls "$dir"/*.json 2>/dev/null | head -1 || true)"
			# A fixture on stdout starts with "{" or "[", unlike a log line or a
			# count that a generating run prints.
			if [[ -n "$json" ]] && head -c 1 "$tmp/out" | grep -q '[{[]' &&
				node -e 'JSON.parse(require("fs").readFileSync(process.argv[1], "utf8"))' "$tmp/out" 2>/dev/null; then
				if ! cmp -s "$tmp/out" "$json"; then
					echo "drift: $json" >&2
					failed=$((failed + 1))
				fi
			fi
			continue
		fi
		checked=$((checked + 1))
		if ! node --experimental-strip-types "$gen" ./pi >"$tmp/out" 2>"$tmp/err"; then
			echo "error: $gen" >&2
			sed -n '1,5p' "$tmp/err" >&2
			failed=$((failed + 1))
			continue
		fi
		if ! cmp -s "$tmp/out" "$golden"; then
			echo "drift: $golden" >&2
			failed=$((failed + 1))
		fi
	done < <(git ls-files '*/testdata/*/generate.mjs')

	# Generated Go sources written outside a testdata directory are not covered by
	# the loop above, and a hand-edited table there would silently disagree with
	# its generator. Each generator's committed output must be byte-identical.
	while IFS= read -r pair; do
		gen="${pair%% *}"
		target="${pair##* }"
		checked=$((checked + 1))
		if ! node "$gen" ./pi 2>"$tmp/err" | gofmt >"$tmp/gen.go"; then
			echo "error: $gen" >&2
			sed -n '1,5p' "$tmp/err" >&2
			failed=$((failed + 1))
			continue
		fi
		if ! cmp -s "$tmp/gen.go" "$target"; then
			echo "drift: $target does not match $gen" >&2
			failed=$((failed + 1))
		fi
	done < <(printf '%s\n' \
		"scripts/gen_bedrock_wire.mjs ai/bedrock_wire_schema.go" \
		"scripts/gen_language_order.mjs internal/highlight/lang_order.go")

	# Catalog JSON is generated from the pin's provider data, and none of the loops
	# above reaches it: a stale or hand-edited table there fails no other check.
	# image_catalog.json stays out until the /images port lands (TODO.md), because
	# the pin labels its models with an API the port does not implement yet.
	check_catalog() {
		local gen="$1" target="$2"
		shift 2
		checked=$((checked + 1))
		if ! python3 "$gen" ./pi "$@" >"$tmp/catalog.json" 2>"$tmp/err"; then
			echo "error: $gen" >&2
			sed -n '1,5p' "$tmp/err" >&2
			failed=$((failed + 1))
			return
		fi
		if ! cmp -s "$tmp/catalog.json" "$target"; then
			echo "drift: $target does not match $gen" >&2
			failed=$((failed + 1))
		fi
	}
	check_catalog scripts/gen_catalog.py ai/models_catalog.json
	check_catalog scripts/gen_classifier_catalog.py ai/classifier_catalog.json openai-decisions
	check_catalog scripts/gen_classifier_catalog.py ai/typesafe_classifier_catalog.json typesafe-system-one
	check_catalog scripts/gen_classifier_catalog.py ai/cloudflare_classifier_catalog.json cloudflare-workers-ai-system-one

	# gen_wordbreak.py also writes a committed Go source, but it reads a UCD
	# directory this repo does not vendor (Unicode 17.0.0, six files), so it cannot
	# regenerate here. Name it rather than leave it silently outside the gate: a
	# hand-edited wordbreak_table.go in a script the tests do not sample otherwise
	# passes every check (measured: corrupting U+1C80..U+1C8A passes `just goldens`
	# and the whole ./tui suite). Pass the directory as WORD_BREAK_UCD to verify it.
	if [[ -n "${WORD_BREAK_UCD:-}" ]]; then
		checked=$((checked + 1))
		if ! python3 scripts/gen_wordbreak.py "$WORD_BREAK_UCD" | gofmt >"$tmp/wb.go" 2>"$tmp/err"; then
			echo "error: scripts/gen_wordbreak.py" >&2
			sed -n '1,5p' "$tmp/err" >&2
			failed=$((failed + 1))
		elif ! cmp -s "$tmp/wb.go" tui/wordbreak_table.go; then
			echo "drift: tui/wordbreak_table.go does not match scripts/gen_wordbreak.py" >&2
			failed=$((failed + 1))
		fi
	else
		notcovered="$notcovered scripts/gen_wordbreak.py:tui/wordbreak_table.go:needs-WORD_BREAK_UCD "
	fi

	# The interactive families share a loader that takes the reference root and
	# pier's palette, so they regenerate as one unit instead of through the loop.
	if [[ -d pi ]]; then
		if node --experimental-strip-types coding/interactive/testdata/regenerate.mjs ./pi >"$tmp/interactive" 2>&1; then
			echo "goldens: $(tail -n 1 "$tmp/interactive")"
		else
			echo "error: coding/interactive/testdata/regenerate.mjs" >&2
			sed -n '1,20p' "$tmp/interactive" >&2
			failed=$((failed + 1))
		fi
	fi

	echo "goldens: $((checked - failed))/$checked regenerate from the pin"
	if [[ -n "$notcovered" ]]; then
		echo "goldens: not covered by this gate:"
		for dir in $notcovered; do echo "  $dir"; done
	fi
	[[ "$failed" -eq 0 ]] || exit 1

# Fast-forward when the history is linear, a merge commit when it is not. The tree
# must be clean, and a conflict aborts the merge and reports the files instead of
# leaving a half-finished one. Nothing is pushed, so the run ends by saying what is
# still to send.
# Sync the current branch with its upstream (fast-forward or merge).
sync:
	#!/usr/bin/env bash
	set -euo pipefail

	if ! git rev-parse --git-dir >/dev/null 2>&1; then
		echo "sync: not a git repository" >&2
		exit 1
	fi

	branch="$(git symbolic-ref -q --short HEAD || true)"
	if [[ -z "$branch" ]]; then
		echo "sync: HEAD is detached; check out a branch first" >&2
		exit 1
	fi

	if [[ -f "$(git rev-parse --git-dir)/MERGE_HEAD" ]]; then
		echo "sync: a merge is already in progress; finish it or run: git merge --abort" >&2
		exit 1
	fi

	if ! upstream="$(git rev-parse --abbrev-ref --symbolic-full-name '@{u}' 2>/dev/null)"; then
		echo "sync: $branch has no upstream; set one with:" >&2
		echo "      git branch --set-upstream-to=origin/$branch $branch" >&2
		exit 1
	fi

	if [[ -n "$(git status --porcelain --untracked-files=no)" ]]; then
		echo "sync: $branch has uncommitted changes; commit or stash them first" >&2
		echo "      (a conflict would otherwise have to be unwound around them)" >&2
		exit 1
	fi

	remote="${upstream%%/*}"
	if ! git fetch --prune --quiet "$remote"; then
		echo "sync: could not fetch from $remote; $branch is unchanged" >&2
		exit 1
	fi

	before="$(git rev-parse HEAD)"
	if ! git merge --ff --no-edit "$upstream"; then
		if [[ -f "$(git rev-parse --git-dir)/MERGE_HEAD" ]]; then
			echo "sync: conflicts in:" >&2
			git diff --name-only --diff-filter=U | sed 's/^/      /' >&2
			git merge --abort
			echo "sync: merge aborted; $branch is unchanged" >&2
			echo "      resolve them in the merge itself with: git merge $upstream" >&2
		else
			echo "sync: merge failed; $branch is unchanged" >&2
		fi
		exit 1
	fi

	after="$(git rev-parse HEAD)"
	if [[ "$before" == "$after" ]]; then
		echo "already up to date with $upstream"
	else
		echo "merged $upstream into $branch ($(git rev-parse --short "$before")..$(git rev-parse --short "$after"))"
	fi

	ahead="$(git rev-list --count "$upstream..HEAD")"
	if [[ "$ahead" != "0" ]]; then
		echo "$ahead commit(s) not pushed yet: git push"
	fi
