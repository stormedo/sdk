import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
	cp,
	mkdir,
	mkdtemp,
	readFile,
	readdir,
	rm,
	writeFile,
} from "node:fs/promises";
import { tmpdir } from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../", import.meta.url));
const output = path.resolve(root, "artifacts");
await rm(output, { recursive: true, force: true });
await mkdir(output, { recursive: true });
const [packed] = JSON.parse(
	execFileSync("npm", ["pack", "--json", "--pack-destination", output], {
		cwd: root,
		encoding: "utf8",
		stdio: ["ignore", "pipe", "inherit"],
	}),
);
const files = new Set(packed.files.map((file) => file.path));
for (const file of [
	"dist/index.js",
	"dist/index.d.ts",
	"src/index.ts",
	"LICENSE",
	"README.md",
])
	assert.ok(files.has(file), `Missing ${file}`);
for (const file of files) {
	if (!file.endsWith(".map")) continue;
	const map = JSON.parse(await readFile(path.join(root, file), "utf8"));
	for (const source of map.sources)
		assert.ok(
			files.has(
				path.posix.normalize(path.posix.join(path.posix.dirname(file), source)),
			),
			`Missing source for ${file}: ${source}`,
		);
}
const temporary = await mkdtemp(path.join(tmpdir(), "stormedo-js-package-"));
try {
	const consumer = path.join(temporary, "javascript");
	const tests = path.join(consumer, "tests");
	await mkdir(tests, { recursive: true });
	await writeFile(
		path.join(consumer, "package.json"),
		JSON.stringify({
			name: "stormedo-package-check",
			private: true,
			type: "module",
		}),
	);
	execFileSync("bun", ["add", path.join(output, packed.filename)], {
		cwd: consumer,
		stdio: "inherit",
	});
	const testFiles = (await readdir(path.join(root, "tests"))).filter((name) =>
		name.endsWith(".test.mjs"),
	);
	for (const name of testFiles) {
		const source = await readFile(path.join(root, "tests", name), "utf8");
		await writeFile(
			path.join(tests, name),
			source.replaceAll('"../dist/index.js"', '"@stormedo/sdk"'),
		);
	}
	const fixtures = path.join(temporary, "fixtures");
	await mkdir(fixtures, { recursive: true });
	await cp(
		path.resolve(root, "../fixtures/delivery-signature-fixtures.json"),
		path.join(fixtures, "delivery-signature-fixtures.json"),
	);
	await writeFile(
		path.join(consumer, "consumer.ts"),
		`import { Stormedo, DeliveryVerifier, type EnqueuedRequest } from "@stormedo/sdk";
const sdk = new Stormedo("test-token");
const result: Promise<EnqueuedRequest> = sdk.send("https://receiver.example/hook", { body: { event: "test" } });
void result;
void new DeliveryVerifier("prj_test");
`,
	);
	execFileSync(
		path.join(root, "node_modules/.bin/tsc"),
		[
			"--noEmit",
			"--strict",
			"--target",
			"ES2022",
			"--module",
			"NodeNext",
			"--moduleResolution",
			"NodeNext",
			"consumer.ts",
		],
		{ cwd: consumer, stdio: "inherit" },
	);
	execFileSync(
		process.execPath,
		[
			"--test",
			"--test-reporter=spec",
			...testFiles.map((name) => path.join(tests, name)),
		],
		{ cwd: consumer, stdio: "inherit" },
	);
	const checksum = createHash("sha256")
		.update(await readFile(path.join(output, packed.filename)))
		.digest("hex");
	await writeFile(
		path.join(output, "SHA256SUMS"),
		`${checksum}  ${packed.filename}\n`,
	);
	console.log(`Verified ${path.join(output, packed.filename)}`);
} finally {
	await rm(temporary, { recursive: true, force: true });
}
