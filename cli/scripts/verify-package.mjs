import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import {
	chmodSync,
	copyFileSync,
	mkdirSync,
	mkdtempSync,
	readFileSync,
	rmSync,
	writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("../", import.meta.url));
const manifest = JSON.parse(readFileSync(join(root, "package.json"), "utf8"));
const version = manifest.version;
assert.ok(
	readFileSync(join(root, "Cargo.toml"), "utf8").includes(
		'version = "' + version + '"',
	),
);
const platforms = [
	"linux-x64",
	"linux-arm64",
	"darwin-x64",
	"darwin-arm64",
	"win32-x64",
	"win32-arm64",
];
const host = process.platform + "-" + process.arch;
assert.ok(platforms.includes(host));
const mode = process.argv[2];
assert.ok(["--release", "--host-only"].includes(mode));
const release = mode === "--release";
const output = join(root, "artifacts", release ? "release" : "local");
mkdirSync(output, { recursive: true });
const home = mkdtempSync(join(tmpdir(), "stormedo-verify-cli-"));
const hash = (file) =>
	createHash("sha256").update(readFileSync(file)).digest("hex");
const npm = (args, cwd) =>
	process.env.npm_execpath?.endsWith("npm-cli.js")
		? execFileSync(process.execPath, [process.env.npm_execpath, ...args], {
				cwd,
				encoding: "utf8",
			})
		: execFileSync("npm", args, { cwd, encoding: "utf8" });
try {
	const stage = join(home, "package");
	mkdirSync(join(stage, "bin"), { recursive: true });
	const sums = [];
	const files = ["stormedo.mjs", "LICENSE", "README.md", "CHANGELOG.md"];
	for (const name of files) copyFileSync(join(root, name), join(stage, name));
	for (const platform of release ? platforms : [host]) {
		const suffix = platform.startsWith("win32") ? ".exe" : "";
		const name = "stormedo-" + platform + suffix;
		const input = release
			? join(root, "artifacts", "native", name)
			: join(root, "target", "release", "stormedo" + suffix);
		const file = join(stage, "bin", name);
		copyFileSync(input, file);
		chmodSync(file, 0o755);
		files.push("bin/" + name);
		copyFileSync(file, join(output, name));
		sums.push(hash(file) + "  " + name);
	}
	const nativeSums = sums.join("\n");
	for (const script of ["install.sh", "install.ps1"]) {
		const file = join(output, script);
		const template = readFileSync(join(root, "scripts", script), "utf8");
		writeFileSync(
			file,
			template
				.replace("@VERSION@", version)
				.replace("@SHA256SUMS@", nativeSums),
		);
		sums.push(hash(file) + "  " + script);
	}
	delete manifest.scripts;
	manifest.private = !release;
	writeFileSync(join(stage, "package.json"), JSON.stringify(manifest, null, 2));
	const [pack] = JSON.parse(
		npm(["pack", "--json", "--pack-destination", output], stage),
	);
	assert.deepEqual(
		pack.files.map((f) => f.path).sort(),
		[...files, "package.json"].sort(),
	);
	const tarball = join(output, pack.filename);
	const cwd = join(home, "consumer");
	mkdirSync(cwd);
	writeFileSync(join(cwd, "package.json"), '{"private":true}');
	npm(
		[
			"install",
			"--offline",
			"--no-audit",
			"--no-fund",
			"--ignore-scripts",
			tarball,
		],
		cwd,
	);
	const installed = join(cwd, "node_modules/@stormedo/cli");
	for (const name of files)
		assert.equal(hash(join(installed, name)), hash(join(stage, name)));
	const options = { cwd, encoding: "utf8", timeout: 10000 };
	assert.equal(
		execFileSync(
			process.execPath,
			[join(installed, "stormedo.mjs"), "--version"],
			options,
		).trim(),
		"stormedo " + version,
	);
	sums.push(hash(tarball) + "  " + pack.filename);
	writeFileSync(join(output, "SHA256SUMS"), sums.join("\n") + "\n");
	console.log("Verified " + tarball);
} finally {
	rmSync(home, { recursive: true, force: true });
}
