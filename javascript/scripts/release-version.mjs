import assert from "node:assert/strict";
import { appendFileSync, readFileSync } from "node:fs";

const { version } = JSON.parse(
	readFileSync(new URL("../package.json", import.meta.url), "utf8"),
);
assert.match(
	version,
	/^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-(alpha|beta|rc)\.(0|[1-9]\d*))?$/,
);
assert.equal(
	process.env.GITHUB_REF_NAME,
	`sdk-js-v${version}`,
	"Release tag must match the package version.",
);
const tag = version.includes("-") ? "next" : "latest";
appendFileSync(process.env.GITHUB_OUTPUT, `version=${version}\ntag=${tag}\n`);
