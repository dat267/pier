// Reference: pi v1.7.0 (fb0fe823), packages/tui/src/components/truncated-text.ts
// (TruncatedText.render) and components/loader.ts (Loader.render): the rows
// TestTruncatedTextAgainstUpstreamGolden and TestLoaderAgainstUpstreamGolden
// compare. The select-list rows of the retired tui/testdata/select_golden.txt
// are covered far more broadly by tui/testdata/select-list/golden.json.
//
// Regenerate from the repository root:
//   node --experimental-strip-types tui/testdata/truncated-loader/generate.mjs ./pi \
//     > tui/testdata/truncated-loader/golden.json
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const root = resolve(process.argv[2] ?? "./pi");
const load = (p) => import(pathToFileURL(resolve(root, p)).href);
const { TruncatedText } = await load("packages/tui/src/components/truncated-text.ts");
const { Loader } = await load("packages/tui/src/components/loader.ts");

const out = [];
const add = (name, lines) => out.push({ name, lines });
for (const [name, text, paddingX, paddingY, width] of [
	["truncate plain", "hello world", 1, 1, 10],
	["truncate multi", "first\nsecond", 0, 0, 8],
	["truncate ansi", "\x1b[31mred\x1b[0m and more", 1, 0, 9],
	["truncate narrow", "abcdef", 2, 0, 4],
]) {
	add(name, new TruncatedText(text, paddingX, paddingY).render(width));
}

// The Go tests wrap spinner and message text in tags so the theme calls are
// observable in the fixture.
const spinnerTag = (text) => `<c>${text}</c>`;
const messageTag = (text) => `<m>${text}</m>`;
let verbatim = new Loader(undefined, spinnerTag, messageTag, "Working", { frames: ["*"], intervalMs: 1000 });
add("loader verbatim", verbatim.render(20));
verbatim.stop();

let custom = new Loader(undefined, spinnerTag, messageTag, "Working", { frames: ["x"], intervalMs: 1000 });
add("loader custom", custom.render(20));
custom.stop();

let noFrame = new Loader(undefined, spinnerTag, messageTag, "Working", { frames: [], intervalMs: 1000 });
add("loader noframe", noFrame.render(20));
noFrame.setMessage("Updated");
add("loader message", noFrame.render(20));
noFrame.stop();

let defaultFrames = new Loader(undefined, spinnerTag, messageTag, "Loading...", undefined);
defaultFrames.stop();
add("loader default-frame0", defaultFrames.render(20));

console.log(JSON.stringify(out, null, "\t"));
