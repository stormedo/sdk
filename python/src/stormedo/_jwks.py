from __future__ import annotations

import asyncio
import base64
import binascii
import ipaddress
import json
import re
import threading
import time
import weakref
from collections import OrderedDict
from dataclasses import dataclass
from urllib.parse import urlsplit

import httpx
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PublicKey

from .errors import DeliveryVerificationError, verification_error

_MAX_JWKS_BYTES = 64 * 1024
_MAX_JWKS_KEYS = 8
_JWKS_TIMEOUT_SECONDS = 5.0
_JWKS_REFRESH_COOLDOWN_SECONDS = 30.0
_MAX_SHARED_JWKS_CACHES = 128
_BASE64URL = re.compile(r"^[A-Za-z0-9_-]+$")


def _monotonic_time() -> float:
    return time.monotonic()


@dataclass(frozen=True, slots=True)
class _CachedKeySet:
    keys: dict[str, Ed25519PublicKey]
    expires_at: float
    generation: int
    etag: str | None


class ProjectJwksCache:
    def __init__(self, url: str) -> None:
        self._url = validate_jwks_url(url)
        self._cached: _CachedKeySet | None = None
        self._generation = 0
        self._lock = threading.Lock()
        self._last_refresh_attempt_at = float("-inf")

    def get_key(self, kid: str) -> Ed25519PublicKey:
        with self._lock:
            key_set = self._current()
            key = key_set.keys.get(kid)
            if key is not None:
                return key
            if (
                _monotonic_time() - self._last_refresh_attempt_at
                < _JWKS_REFRESH_COOLDOWN_SECONDS
            ):
                raise verification_error("unknown_signing_key")
            key_set = self._refresh(force=True, previous_generation=key_set.generation)
            key = key_set.keys.get(kid)
            if key is None:
                raise verification_error("unknown_signing_key")
            return key

    def _current(self) -> _CachedKeySet:
        if self._cached is not None and _monotonic_time() < self._cached.expires_at:
            return self._cached
        return self._refresh(force=False, previous_generation=0)

    def _refresh(self, *, force: bool, previous_generation: int) -> _CachedKeySet:
        if (
            force
            and self._cached is not None
            and self._cached.generation > previous_generation
        ):
            return self._cached
        if (
            not force
            and self._cached is not None
            and _monotonic_time() < self._cached.expires_at
        ):
            return self._cached
        self._last_refresh_attempt_at = _monotonic_time()
        self._cached = _fetch_key_set(self._url, self._cached, self._next_generation())
        return self._cached

    def _next_generation(self) -> int:
        self._generation += 1
        return self._generation


class AsyncProjectJwksCache:
    def __init__(self, url: str) -> None:
        self._url = validate_jwks_url(url)
        self._cached: _CachedKeySet | None = None
        self._generation = 0
        self._lock = asyncio.Lock()
        self._last_refresh_attempt_at = float("-inf")

    async def get_key(self, kid: str) -> Ed25519PublicKey:
        async with self._lock:
            key_set = await self._current()
            key = key_set.keys.get(kid)
            if key is not None:
                return key
            if (
                _monotonic_time() - self._last_refresh_attempt_at
                < _JWKS_REFRESH_COOLDOWN_SECONDS
            ):
                raise verification_error("unknown_signing_key")
            key_set = await self._refresh(
                force=True, previous_generation=key_set.generation
            )
            key = key_set.keys.get(kid)
            if key is None:
                raise verification_error("unknown_signing_key")
            return key

    async def _current(self) -> _CachedKeySet:
        if self._cached is not None and _monotonic_time() < self._cached.expires_at:
            return self._cached
        return await self._refresh(force=False, previous_generation=0)

    async def _refresh(
        self, *, force: bool, previous_generation: int
    ) -> _CachedKeySet:
        if (
            force
            and self._cached is not None
            and self._cached.generation > previous_generation
        ):
            return self._cached
        if (
            not force
            and self._cached is not None
            and _monotonic_time() < self._cached.expires_at
        ):
            return self._cached
        self._last_refresh_attempt_at = _monotonic_time()
        self._cached = await _fetch_key_set_async(
            self._url, self._cached, self._next_generation()
        )
        return self._cached

    def _next_generation(self) -> int:
        self._generation += 1
        return self._generation


_shared_sync_caches: OrderedDict[str, ProjectJwksCache] = OrderedDict()
_shared_sync_caches_lock = threading.Lock()
_shared_async_caches: weakref.WeakKeyDictionary[
    asyncio.AbstractEventLoop, OrderedDict[str, AsyncProjectJwksCache]
] = weakref.WeakKeyDictionary()
_shared_async_caches_lock = threading.Lock()


def get_project_jwks_cache(url: str) -> ProjectJwksCache:
    validated_url = validate_jwks_url(url)
    with _shared_sync_caches_lock:
        cache = _shared_sync_caches.pop(validated_url, None)
        if cache is None:
            cache = ProjectJwksCache(validated_url)
        _shared_sync_caches[validated_url] = cache
        if len(_shared_sync_caches) > _MAX_SHARED_JWKS_CACHES:
            _shared_sync_caches.popitem(last=False)
        return cache


def get_async_project_jwks_cache(url: str) -> AsyncProjectJwksCache:
    validated_url = validate_jwks_url(url)
    loop = asyncio.get_running_loop()
    with _shared_async_caches_lock:
        loop_caches = _shared_async_caches.setdefault(loop, OrderedDict())
        cache = loop_caches.pop(validated_url, None)
        if cache is None:
            cache = AsyncProjectJwksCache(validated_url)
        loop_caches[validated_url] = cache
        if len(loop_caches) > _MAX_SHARED_JWKS_CACHES:
            loop_caches.popitem(last=False)
        return cache


def validate_jwks_url(value: str) -> str:
    if not isinstance(value, str) or not value:
        raise TypeError("jwks_url must be an absolute URL")
    try:
        parsed = urlsplit(value)
    except ValueError as error:
        raise TypeError("jwks_url must be an absolute URL") from error
    if (
        not parsed.hostname
        or parsed.query
        or parsed.fragment
        or parsed.username
        or parsed.password
    ):
        raise TypeError(
            "jwks_url must not include credentials, a query, or a fragment"
        )
    if parsed.scheme == "https":
        return value
    if parsed.scheme == "http" and _is_loopback(parsed.hostname):
        return value
    raise TypeError("jwks_url must use HTTPS except for loopback development")


def _fetch_key_set(
    url: str, cached: _CachedKeySet | None, generation: int
) -> _CachedKeySet:
    headers = {"Accept": "application/json"}
    if cached is not None and cached.etag is not None:
        headers["If-None-Match"] = cached.etag
    try:
        with httpx.Client(
            timeout=_JWKS_TIMEOUT_SECONDS, follow_redirects=False
        ) as client:
            with client.stream("GET", url, headers=headers) as response:
                return _read_response(response, cached, generation)
    except DeliveryVerificationError:
        raise
    except httpx.HTTPError as error:
        raise verification_error("jwks_unavailable") from error


async def _fetch_key_set_async(
    url: str, cached: _CachedKeySet | None, generation: int
) -> _CachedKeySet:
    headers = {"Accept": "application/json"}
    if cached is not None and cached.etag is not None:
        headers["If-None-Match"] = cached.etag
    try:
        async with httpx.AsyncClient(
            timeout=_JWKS_TIMEOUT_SECONDS, follow_redirects=False
        ) as client:
            async with client.stream("GET", url, headers=headers) as response:
                return await _read_response_async(response, cached, generation)
    except DeliveryVerificationError:
        raise
    except httpx.HTTPError as error:
        raise verification_error("jwks_unavailable") from error


def _read_response(
    response: httpx.Response, cached: _CachedKeySet | None, generation: int
) -> _CachedKeySet:
    expires_at = _cache_expiry(response.headers.get("cache-control"))
    if response.status_code == 304:
        return _not_modified(cached, expires_at, generation)
    if not response.is_success:
        raise verification_error("jwks_unavailable")
    _validate_content_length(response.headers.get("content-length"))
    body = bytearray()
    for chunk in response.iter_bytes():
        body.extend(chunk)
        if len(body) > _MAX_JWKS_BYTES:
            raise verification_error("invalid_jwks")
    return _new_key_set(bytes(body), response, expires_at, generation)


async def _read_response_async(
    response: httpx.Response, cached: _CachedKeySet | None, generation: int
) -> _CachedKeySet:
    expires_at = _cache_expiry(response.headers.get("cache-control"))
    if response.status_code == 304:
        return _not_modified(cached, expires_at, generation)
    if not response.is_success:
        raise verification_error("jwks_unavailable")
    _validate_content_length(response.headers.get("content-length"))
    body = bytearray()
    async for chunk in response.aiter_bytes():
        body.extend(chunk)
        if len(body) > _MAX_JWKS_BYTES:
            raise verification_error("invalid_jwks")
    return _new_key_set(bytes(body), response, expires_at, generation)


def _new_key_set(
    body: bytes, response: httpx.Response, expires_at: float, generation: int
) -> _CachedKeySet:
    return _CachedKeySet(
        keys=_parse_key_set(body),
        expires_at=expires_at,
        generation=generation,
        etag=response.headers.get("etag"),
    )


def _not_modified(
    cached: _CachedKeySet | None, expires_at: float, generation: int
) -> _CachedKeySet:
    if cached is None:
        raise verification_error("invalid_jwks")
    return _CachedKeySet(cached.keys, expires_at, generation, cached.etag)


def _parse_key_set(body: bytes) -> dict[str, Ed25519PublicKey]:
    try:
        decoded = json.loads(body.decode("utf-8", errors="strict"))
    except (UnicodeDecodeError, json.JSONDecodeError) as error:
        raise verification_error("invalid_jwks") from error
    if not isinstance(decoded, dict) or not isinstance(decoded.get("keys"), list):
        raise verification_error("invalid_jwks")
    candidates = decoded["keys"]
    if len(candidates) > _MAX_JWKS_KEYS:
        raise verification_error("invalid_jwks")
    keys: dict[str, Ed25519PublicKey] = {}
    for candidate in candidates:
        kid, key = _parse_public_key(candidate)
        if kid in keys:
            raise verification_error("invalid_jwks")
        keys[kid] = key
    return keys


def _parse_public_key(value: object) -> tuple[str, Ed25519PublicKey]:
    if (
        not isinstance(value, dict)
        or value.get("kty") != "OKP"
        or value.get("crv") != "Ed25519"
        or value.get("alg") != "EdDSA"
        or value.get("use") != "sig"
        or not isinstance(value.get("kid"), str)
        or not value["kid"]
        or not isinstance(value.get("x"), str)
        or not _BASE64URL.fullmatch(value["x"])
        or "d" in value
    ):
        raise verification_error("invalid_jwks")
    try:
        public_bytes = _decode_base64url(value["x"])
        if len(public_bytes) != 32:
            raise ValueError
        key = Ed25519PublicKey.from_public_bytes(public_bytes)
    except ValueError as error:
        raise verification_error("invalid_jwks") from error
    return value["kid"], key


def _validate_content_length(value: str | None) -> None:
    if value is None:
        return
    try:
        length = int(value)
    except ValueError as error:
        raise verification_error("invalid_jwks") from error
    if length < 0 or length > _MAX_JWKS_BYTES:
        raise verification_error("invalid_jwks")


def _cache_expiry(value: str | None) -> float:
    now = _monotonic_time()
    if value is None or re.search(r"(?:^|,)\s*(?:no-store|no-cache)\b", value, re.I):
        return now
    match = re.search(r'(?:^|,)\s*max-age\s*=\s*"?(\d+)"?', value, re.I)
    return now if match is None else now + int(match.group(1))


def _decode_base64url(value: str) -> bytes:
    padding = "=" * (-len(value) % 4)
    try:
        decoded = base64.urlsafe_b64decode(value + padding)
    except (ValueError, binascii.Error) as error:
        raise ValueError("invalid base64url") from error
    if base64.urlsafe_b64encode(decoded).rstrip(b"=").decode("ascii") != value:
        raise ValueError("non-canonical base64url")
    return decoded


def _is_loopback(hostname: str) -> bool:
    if hostname == "localhost":
        return True
    try:
        return ipaddress.ip_address(hostname).is_loopback
    except ValueError:
        return False
