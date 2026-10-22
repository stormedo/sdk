import { verificationError } from "./errors.js";

const UTF8 = new TextDecoder("utf-8", { fatal: true });

export function parseTokenJson(bytes: Uint8Array): Record<string, unknown> {
	let source: string;
	try {
		source = UTF8.decode(bytes);
	} catch {
		throw verificationError("malformed_token");
	}

	let parsed: unknown;
	try {
		parsed = JSON.parse(source);
	} catch {
		throw verificationError("malformed_token");
	}

	if (!isJsonObject(parsed)) {
		throw verificationError("malformed_token");
	}

	rejectDuplicateTopLevelKeys(source);
	return parsed;
}

function isJsonObject(value: unknown): value is Record<string, unknown> {
	return typeof value === "object" && value !== null && !Array.isArray(value);
}

function rejectDuplicateTopLevelKeys(source: string): void {
	const keys = new Set<string>();
	let index = skipWhitespace(source, 0);
	if (source[index] !== "{") {
		throw verificationError("malformed_token");
	}
	index = skipWhitespace(source, index + 1);

	while (source[index] !== "}") {
		if (source[index] !== '"') {
			throw verificationError("malformed_token");
		}
		const keyEnd = stringEnd(source, index);
		let key: string;
		try {
			key = JSON.parse(source.slice(index, keyEnd));
		} catch {
			throw verificationError("malformed_token");
		}
		if (keys.has(key)) {
			throw verificationError("malformed_token");
		}
		keys.add(key);

		index = skipWhitespace(source, keyEnd);
		if (source[index] !== ":") {
			throw verificationError("malformed_token");
		}
		index = skipJsonValue(source, skipWhitespace(source, index + 1));
		index = skipWhitespace(source, index);
		if (source[index] === ",") {
			index = skipWhitespace(source, index + 1);
			continue;
		}
		if (source[index] !== "}") {
			throw verificationError("malformed_token");
		}
	}

	if (skipWhitespace(source, index + 1) !== source.length) {
		throw verificationError("malformed_token");
	}
}

function skipJsonValue(source: string, index: number): number {
	const first = source[index];
	if (first === '"') {
		return stringEnd(source, index);
	}
	if (first === "{") {
		return containerEnd(source, index, "{", "}");
	}
	if (first === "[") {
		return containerEnd(source, index, "[", "]");
	}

	while (index < source.length) {
		const character = source[index];
		if (
			character === "," ||
			character === "}" ||
			character === "]" ||
			isWhitespace(character)
		) {
			break;
		}
		index += 1;
	}
	return index;
}

function containerEnd(
	source: string,
	index: number,
	open: "{" | "[",
	close: "}" | "]",
): number {
	let depth = 0;
	while (index < source.length) {
		const character = source[index];
		if (character === '"') {
			index = stringEnd(source, index);
			continue;
		}
		if (character === open) {
			depth += 1;
		} else if (character === close) {
			depth -= 1;
			if (depth === 0) {
				return index + 1;
			}
		}
		index += 1;
	}
	throw verificationError("malformed_token");
}

function stringEnd(source: string, start: number): number {
	let escaped = false;
	for (let index = start + 1; index < source.length; index += 1) {
		const character = source[index];
		if (escaped) {
			escaped = false;
			continue;
		}
		if (character === "\\") {
			escaped = true;
			continue;
		}
		if (character === '"') {
			return index + 1;
		}
	}
	throw verificationError("malformed_token");
}

function skipWhitespace(source: string, index: number): number {
	while (index < source.length && isWhitespace(source[index])) {
		index += 1;
	}
	return index;
}

function isWhitespace(character: string | undefined): boolean {
	return (
		character === " " ||
		character === "\n" ||
		character === "\r" ||
		character === "\t"
	);
}
