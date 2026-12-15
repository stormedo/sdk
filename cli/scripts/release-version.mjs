import assert from "node:assert/strict";
import { appendFileSync, readFileSync } from "node:fs";

const { name, version } = JSON.parse(readFileSync(0, "utf8"));
assert.equal(name, "@stormedo/cli");
assert.match(
	version,
	/^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-(alpha|beta|rc)\.(0|[1-9]\d*))?$/,
);
assert.equal(process.argv[2], "cli-v" + version);
const tag = version.includes("-") ? "next" : "latest";
appendFileSync(process.env.GITHUB_OUTPUT, `version=${version}\ntag=${tag}\n`);
