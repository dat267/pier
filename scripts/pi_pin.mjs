// Shared read-only upstream check for the golden generators.
//
// The pin lives in AGENTS.md, which `just reference` and `just fetch-reference`
// also parse, so bumping it edits one line and nothing here. A generator that
// imports this refuses to run against any other checkout: a fixture generated
// from the wrong revision silently answers the wrong question.
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import { fileURLToPath } from "node:url";

const agents = readFileSync(resolve(dirname(fileURLToPath(import.meta.url)), "..", "AGENTS.md"), "utf8");
const pin = agents.match(/upstream implementation \(v([0-9.]+), `([0-9a-f]+)`\)/);
if (!pin) throw new Error("no pi pin in AGENTS.md");

export const pinTag = `v${pin[1]}`;
export const pinCommit = pin[2];

// requirePin throws unless the checkout at root is the pinned commit.
export function requirePin(root) {
	const head = execFileSync("git", ["-C", root, "rev-parse", "HEAD"], { encoding: "utf8" }).trim();
	if (!head.startsWith(pinCommit)) {
		throw new Error(`generator requires pi ${pinTag} (${pinCommit}); ${root} is at ${head.slice(0, 9)}`);
	}
}
