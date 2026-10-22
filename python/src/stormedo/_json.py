from __future__ import annotations

import json

from .errors import verification_error


def parse_token_json(value: bytes) -> dict[str, object]:
    try:
        source = value.decode("utf-8", errors="strict")
        parsed = json.loads(source, object_pairs_hook=_unique_object)
    except (UnicodeDecodeError, ValueError, RecursionError) as error:
        raise verification_error("malformed_token") from error
    if not isinstance(parsed, dict):
        raise verification_error("malformed_token")
    return parsed


def _unique_object(pairs: list[tuple[str, object]]) -> dict[str, object]:
    result: dict[str, object] = {}
    for key, value in pairs:
        if key in result:
            raise ValueError("duplicate JSON key")
        result[key] = value
    return result
