from __future__ import annotations

import base64
import binascii
import hashlib
import hmac
import re
import time
from collections.abc import Iterable, Mapping
from dataclasses import dataclass
from datetime import datetime, timezone
from typing import Any, Protocol, Union, cast, overload
from urllib.parse import quote

from cryptography.exceptions import InvalidSignature
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey

from ._json import parse_token_json
from ._jwks import (
    get_async_project_jwks_cache,
    get_project_jwks_cache,
    validate_jwks_url,
)
from .errors import verification_error
from .types import AuthenticatedDelivery, VerifiedDelivery

_DEFAULT_ISSUER = "https://api.stormedo.com"
_MAX_TOKEN_BYTES = 16 * 1024
_MAX_REQUEST_ID_BYTES = 255
_CLOCK_TOLERANCE_SECONDS = 60
_BASE64URL = re.compile(r"^[A-Za-z0-9_-]+$")
_BODY_DIGEST = re.compile(r"^[A-Za-z0-9_-]{43}$")
_SIGNATURE_HEADER = "stormedo-signature"
_REQUEST_ID_HEADER = "stormedo-request-id"
_UNSET: Any = object()


class _MultiValueHeaders(Protocol):
    def get_all(self, name: str) -> Any: ...


DeliveryHeaders = Union[
    Mapping[str, Any],
    _MultiValueHeaders,
    Iterable[tuple[Union[str, bytes], Union[str, bytes]]],
]


@dataclass(frozen=True, slots=True)
class _TokenParts:
    signing_input: bytes
    payload: bytes
    signature: bytes
    kid: str


@dataclass(frozen=True, slots=True)
class _AuthenticatedContext:
    request_id: str
    project_id: str
    destination: str
    method: str
    issued_at: datetime
    expires_at: datetime
    body_digest: bytes


class DeliveryVerifier:
    def __init__(
        self,
        project_id: str,
        *,
        issuer: str = _DEFAULT_ISSUER,
        jwks_url: str | None = None,
    ) -> None:
        self._issuer, self._project_id, resolved_jwks_url = _resolve_config(
            project_id, issuer, jwks_url
        )
        self._jwks = get_project_jwks_cache(resolved_jwks_url)

    @overload
    def authenticate_delivery(
        self,
        *,
        signature: str,
        request_id: str,
        expected_url: str,
        method: str,
    ) -> AuthenticatedDelivery: ...

    @overload
    def authenticate_delivery(
        self,
        *,
        headers: DeliveryHeaders,
        expected_url: str,
        method: str,
    ) -> AuthenticatedDelivery: ...

    def authenticate_delivery(
        self,
        *,
        expected_url: str,
        method: str,
        signature: str = _UNSET,
        request_id: str = _UNSET,
        headers: DeliveryHeaders = _UNSET,
    ) -> AuthenticatedDelivery:
        signature, request_id = _delivery_headers(signature, request_id, headers)
        context = self._authenticate(signature, request_id, expected_url, method)
        return _authenticated_delivery(context)

    @overload
    def verify_delivery(
        self,
        *,
        signature: str,
        request_id: str,
        expected_url: str,
        method: str,
        raw_body: bytes | bytearray | memoryview,
    ) -> VerifiedDelivery: ...

    @overload
    def verify_delivery(
        self,
        *,
        headers: DeliveryHeaders,
        expected_url: str,
        method: str,
        raw_body: bytes | bytearray | memoryview,
    ) -> VerifiedDelivery: ...

    def verify_delivery(
        self,
        *,
        expected_url: str,
        method: str,
        raw_body: bytes | bytearray | memoryview,
        signature: str = _UNSET,
        request_id: str = _UNSET,
        headers: DeliveryHeaders = _UNSET,
    ) -> VerifiedDelivery:
        _validate_raw_body(raw_body)
        signature, request_id = _delivery_headers(signature, request_id, headers)
        context = self._authenticate(signature, request_id, expected_url, method)
        return _verify_body(context, raw_body)

    def _authenticate(
        self, signature: str, request_id: str, expected_url: str, method: str
    ) -> _AuthenticatedContext:
        parts = _parse_token(signature, request_id)
        key = self._jwks.get_key(parts.kid)
        _verify_signature(key, parts)
        return _validate_claims(
            parse_token_json(parts.payload),
            request_id=request_id,
            expected_url=expected_url,
            expected_method=method,
            issuer=self._issuer,
            project_id=self._project_id,
        )


class AsyncDeliveryVerifier:
    def __init__(
        self,
        project_id: str,
        *,
        issuer: str = _DEFAULT_ISSUER,
        jwks_url: str | None = None,
    ) -> None:
        self._issuer, self._project_id, resolved_jwks_url = _resolve_config(
            project_id, issuer, jwks_url
        )
        self._jwks_url = validate_jwks_url(resolved_jwks_url)

    @overload
    async def authenticate_delivery(
        self,
        *,
        signature: str,
        request_id: str,
        expected_url: str,
        method: str,
    ) -> AuthenticatedDelivery: ...

    @overload
    async def authenticate_delivery(
        self,
        *,
        headers: DeliveryHeaders,
        expected_url: str,
        method: str,
    ) -> AuthenticatedDelivery: ...

    async def authenticate_delivery(
        self,
        *,
        expected_url: str,
        method: str,
        signature: str = _UNSET,
        request_id: str = _UNSET,
        headers: DeliveryHeaders = _UNSET,
    ) -> AuthenticatedDelivery:
        signature, request_id = _delivery_headers(signature, request_id, headers)
        context = await self._authenticate(signature, request_id, expected_url, method)
        return _authenticated_delivery(context)

    @overload
    async def verify_delivery(
        self,
        *,
        signature: str,
        request_id: str,
        expected_url: str,
        method: str,
        raw_body: bytes | bytearray | memoryview,
    ) -> VerifiedDelivery: ...

    @overload
    async def verify_delivery(
        self,
        *,
        headers: DeliveryHeaders,
        expected_url: str,
        method: str,
        raw_body: bytes | bytearray | memoryview,
    ) -> VerifiedDelivery: ...

    async def verify_delivery(
        self,
        *,
        expected_url: str,
        method: str,
        raw_body: bytes | bytearray | memoryview,
        signature: str = _UNSET,
        request_id: str = _UNSET,
        headers: DeliveryHeaders = _UNSET,
    ) -> VerifiedDelivery:
        _validate_raw_body(raw_body)
        signature, request_id = _delivery_headers(signature, request_id, headers)
        context = await self._authenticate(signature, request_id, expected_url, method)
        return _verify_body(context, raw_body)

    async def _authenticate(
        self, signature: str, request_id: str, expected_url: str, method: str
    ) -> _AuthenticatedContext:
        parts = _parse_token(signature, request_id)
        key = await get_async_project_jwks_cache(self._jwks_url).get_key(parts.kid)
        _verify_signature(key, parts)
        return _validate_claims(
            parse_token_json(parts.payload),
            request_id=request_id,
            expected_url=expected_url,
            expected_method=method,
            issuer=self._issuer,
            project_id=self._project_id,
        )


def _delivery_headers(
    signature: str, request_id: str, headers: DeliveryHeaders
) -> tuple[str, str]:
    if headers is _UNSET:
        if signature is _UNSET or request_id is _UNSET:
            raise TypeError("pass either headers or both signature and request_id")
        return signature, request_id
    if signature is not _UNSET or request_id is not _UNSET:
        raise TypeError("pass either headers or signature and request_id, not both")
    return (
        _single_header(headers, _SIGNATURE_HEADER),
        _single_header(headers, _REQUEST_ID_HEADER),
    )


def _single_header(headers: DeliveryHeaders, name: str) -> str:
    values = _header_values(headers, name)
    if len(values) > 1:
        raise verification_error("duplicated_header")
    value = values[0] if values else None
    if isinstance(value, bytes):
        value = value.decode("latin-1")
    if not isinstance(value, str) or not value:
        raise verification_error("missing_header")
    if "," in value:
        raise verification_error("duplicated_header")
    return value


def _header_values(headers: object, name: str) -> list[object]:
    if isinstance(headers, (str, bytes, bytearray, memoryview)):
        raise TypeError(_HEADERS_TYPE_MESSAGE)
    getlist = getattr(headers, "getlist", None)
    if callable(getlist):
        return list(getlist(name))
    getall = getattr(headers, "getall", None)
    if callable(getall):
        return list(getall(name, ()))
    get_all = getattr(headers, "get_all", None)
    if callable(get_all):
        return list(get_all(name) or ())
    pairs = headers.items() if isinstance(headers, Mapping) else headers
    if not isinstance(pairs, Iterable):
        raise TypeError(_HEADERS_TYPE_MESSAGE)
    values: list[object] = []
    for pair in pairs:
        if not isinstance(pair, tuple) or len(pair) != 2:
            raise TypeError(_HEADERS_TYPE_MESSAGE)
        key, value = cast("tuple[object, object]", pair)
        if isinstance(key, bytes):
            key = key.decode("latin-1")
        if not isinstance(key, str) or key.lower() != name:
            continue
        if isinstance(value, (list, tuple)):
            values.extend(cast("list[object] | tuple[object, ...]", value))
        elif value is not None:
            values.append(value)
    return values


_HEADERS_TYPE_MESSAGE = (
    "headers must be a header mapping, a framework header object, "
    "or an iterable of (name, value) pairs"
)


def _parse_token(signature: str, request_id: str) -> _TokenParts:
    if not isinstance(signature, str) or not isinstance(request_id, str):
        raise verification_error("missing_header")
    if not signature or not request_id:
        raise verification_error("missing_header")
    if len(signature.encode("utf-8")) > _MAX_TOKEN_BYTES:
        raise verification_error("token_too_large")
    if len(request_id.encode("utf-8")) > _MAX_REQUEST_ID_BYTES:
        raise verification_error("malformed_header")
    encoded_parts = signature.split(".")
    if len(encoded_parts) != 3 or any(
        not part or not _BASE64URL.fullmatch(part) for part in encoded_parts
    ):
        raise verification_error("malformed_token")
    protected, payload, encoded_signature = encoded_parts
    header = parse_token_json(_decode_part(protected))
    _validate_protected_header(header)
    kid = header.get("kid")
    if not isinstance(kid, str) or not kid:
        raise verification_error("malformed_token")
    return _TokenParts(
        signing_input=f"{protected}.{payload}".encode("ascii"),
        payload=_decode_part(payload),
        signature=_decode_part(encoded_signature),
        kid=kid,
    )


def _validate_protected_header(header: dict[str, object]) -> None:
    if header.get("alg") != "EdDSA":
        raise verification_error("unsupported_algorithm")
    if header.get("typ") != "stormedo-delivery+jwt":
        raise verification_error("unsupported_token_type")
    if any(name in header for name in ("jku", "jwk", "x5u", "x5c", "crit", "b64")):
        raise verification_error("malformed_token")


def _verify_signature(key: Ed25519PublicKey, parts: _TokenParts) -> None:
    try:
        key.verify(parts.signature, parts.signing_input)
    except (InvalidSignature, ValueError) as error:
        raise verification_error("invalid_signature") from error


def _validate_claims(
    claims: dict[str, object],
    *,
    request_id: str,
    expected_url: str,
    expected_method: str,
    issuer: str,
    project_id: str,
) -> _AuthenticatedContext:
    version = _required_integer(claims, "ver")
    if version != 1:
        raise verification_error("unsupported_profile_version")
    token_issuer = _required_string(claims, "iss")
    token_project = _required_string(claims, "sub")
    destination = _required_string(claims, "aud")
    token_request_id = _required_string(claims, "jti")
    issued_at = _required_integer(claims, "iat")
    not_before = _required_integer(claims, "nbf")
    expires_at = _required_integer(claims, "exp")
    method = _required_string(claims, "method")
    encoded_body_digest = _required_string(claims, "body_sha256")
    if token_issuer != issuer:
        raise verification_error("issuer_mismatch")
    if token_project != project_id:
        raise verification_error("project_mismatch")
    if destination != expected_url:
        raise verification_error("audience_mismatch")
    if not isinstance(expected_method, str) or method != expected_method.upper():
        raise verification_error("method_mismatch")
    if token_request_id != request_id:
        raise verification_error("request_id_mismatch")
    now = int(time.time())
    if (
        issued_at > now + _CLOCK_TOLERANCE_SECONDS
        or not_before > now + _CLOCK_TOLERANCE_SECONDS
    ):
        raise verification_error("token_not_yet_valid")
    if expires_at <= now - _CLOCK_TOLERANCE_SECONDS:
        raise verification_error("token_expired")
    try:
        issued_at_date = datetime.fromtimestamp(issued_at, timezone.utc)
        expires_at_date = datetime.fromtimestamp(expires_at, timezone.utc)
    except (OverflowError, OSError, ValueError) as error:
        raise verification_error("malformed_token") from error
    return _AuthenticatedContext(
        request_id=token_request_id,
        project_id=token_project,
        destination=destination,
        method=method,
        issued_at=issued_at_date,
        expires_at=expires_at_date,
        body_digest=_decode_body_digest(encoded_body_digest),
    )


def _verify_body(
    context: _AuthenticatedContext, raw_body: bytes | bytearray | memoryview
) -> VerifiedDelivery:
    digest = hashlib.sha256(bytes(raw_body)).digest()
    if not hmac.compare_digest(digest, context.body_digest):
        raise verification_error("body_mismatch")
    return VerifiedDelivery(
        request_id=context.request_id,
        project_id=context.project_id,
        destination=context.destination,
        method=context.method,
        issued_at=context.issued_at,
        expires_at=context.expires_at,
    )


def _authenticated_delivery(context: _AuthenticatedContext) -> AuthenticatedDelivery:
    return AuthenticatedDelivery(
        request_id=context.request_id,
        project_id=context.project_id,
        destination=context.destination,
        method=context.method,
        issued_at=context.issued_at,
        expires_at=context.expires_at,
    )


def _decode_body_digest(value: str) -> bytes:
    if not _BODY_DIGEST.fullmatch(value):
        raise verification_error("malformed_body_digest")
    try:
        decoded = _decode_base64url(value)
    except ValueError as error:
        raise verification_error("malformed_body_digest") from error
    if len(decoded) != 32:
        raise verification_error("malformed_body_digest")
    return decoded


def _decode_part(value: str) -> bytes:
    try:
        return _decode_base64url(value)
    except ValueError as error:
        raise verification_error("malformed_token") from error


def _decode_base64url(value: str) -> bytes:
    try:
        decoded = base64.urlsafe_b64decode(value + "=" * (-len(value) % 4))
    except (ValueError, binascii.Error) as error:
        raise ValueError("invalid base64url") from error
    if base64.urlsafe_b64encode(decoded).rstrip(b"=").decode("ascii") != value:
        raise ValueError("non-canonical base64url")
    return decoded


def _required_string(claims: dict[str, object], name: str) -> str:
    value = claims.get(name)
    if not isinstance(value, str):
        raise verification_error("malformed_token")
    return value


def _required_integer(claims: dict[str, object], name: str) -> int:
    value = claims.get(name)
    if not isinstance(value, int) or isinstance(value, bool):
        raise verification_error("malformed_token")
    if not -(2**53 - 1) <= value <= 2**53 - 1:
        raise verification_error("malformed_token")
    return value


def _resolve_config(
    project_id: str, issuer: str, jwks_url: str | None
) -> tuple[str, str, str]:
    if not isinstance(project_id, str) or not project_id:
        raise TypeError("project_id must not be empty")
    if not isinstance(issuer, str) or not issuer:
        raise TypeError("issuer must not be empty")
    resolved_jwks_url = (
        f"{issuer.rstrip('/')}/projects/{quote(project_id, safe='')}/"
        "delivery-signing-keys/jwks.json"
        if jwks_url is None
        else jwks_url
    )
    return issuer, project_id, resolved_jwks_url


def _validate_raw_body(raw_body: object) -> None:
    if not isinstance(raw_body, (bytes, bytearray, memoryview)):
        raise TypeError("raw_body must be bytes-like")
