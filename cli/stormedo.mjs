#!/usr/bin/env node
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const suffix = process.platform === "win32" ? ".exe" : "";
const name = "stormedo-" + process.platform + "-" + process.arch + suffix;
const binary = fileURLToPath(new URL("./bin/" + name, import.meta.url));
const result = spawnSync(binary, process.argv.slice(2), { stdio: "inherit" });
if (result.error) {
	console.error(
		"Stormedo could not start on this platform. See https://stormedo.com/setup.md",
	);
}
process.exitCode = result.status ?? 1;
