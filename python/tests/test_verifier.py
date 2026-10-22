import asyncio
import base64
import hashlib
import itertools
import json
import threading
import time
from dataclasses import dataclass, field
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Iterator

import pytest
from cryptography.hazmat.primitives import serialization
from cryptography.hazmat.primitives.asymmetric.ed25519 import Ed25519PrivateKey

from stormedo import (
    AsyncDeliveryVerifier,
    DeliveryVerificationError,
    DeliveryVerifier,
)


ISSUER = "https://api.stormedo.example"
PROJECT_ID = "prj_test_project"
REQUEST_ID = "req_test_request"
DESTINATION = "https://receiver.example.com/customers/123?event=created"
METHOD = "PATCH"
JWKS_SERVER_IDS = itertools.count(1)


@dataclass(frozen=True)
class _SigningFixture:
    kid: str
    private_key: Ed25519PrivateKey
    public_jwk: dict[str, object]


@dataclass
class _JwksState:
    responses: list[list[dict[str, object]]] = field(default_factory=list)
    requests: int = 0
    if_none_match: list[str | None] = field(default_factory=list)
    lock: threading.Lock = field(default_factory=threading.Lock)

    def next_response(self, if_none_match: str | None) -> list[dict[str, object]]:
        with self.lock:
            index = min(self.requests, len(self.responses) - 1)
            self.requests += 1
            self.if_none_match.append(if_none_match)
            return self.responses[index]


@dataclass(frozen=True)
class _JwksServer:
    url: str
    state: _JwksState


@pytest.fixture
def jwks_server() -> Iterator[_JwksServer]:
    state = _JwksState()

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self) -> None:
            keys = state.next_response(self.headers.get("If-None-Match"))
            body = json.dumps({"keys": keys}, separators=(",", ":")).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Cache-Control", "public, max-age=300")
            self.send_header("ETag", '"test-etag"')
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, _format: str, *args: object) -> None:
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        host, port = server.server_address
        server_id = next(JWKS_SERVER_IDS)
        yield _JwksServer(f"http://{host}:{port}/jwks-{server_id}.json", state)
    finally:
        server.shutdown()
        server.server_close()
        thread.join()


def test_authentication_and_complete_payload_verification_are_distinct(
    jwks_server: _JwksServer,
) -> None:
    signing = _signing_fixture("key_active")
    jwks_server.state.responses = [[signing.public_jwk]]
    raw_body = bytes([0, 159, 146, 150, 10])
    token = _delivery_token(signing, raw_body)
    verifier = _verifier(jwks_server)

    authenticated = verifier.authenticate_delivery(
        signature=token,
        request_id=REQUEST_ID,
        expected_url=DESTINATION,
        method=METHOD,
    )
    verified = verifier.verify_delivery(
        signature=token,
        request_id=REQUEST_ID,
        expected_url=DESTINATION,
        method=METHOD,
        raw_body=raw_body,
    )

    assert authenticated.payload_integrity == "unchecked"
    assert verified.payload_integrity == "verified"
    assert jwks_server.state.requests == 1

    with pytest.raises(DeliveryVerificationError) as raised:
        verifier.verify_delivery(
            signature=token,
            request_id=REQUEST_ID,
            expected_url=DESTINATION,
            method=METHOD,
            raw_body=raw_body + b"\x01",
        )
    assert raised.value.code == "body_mismatch"


def test_unknown_key_triggers_one_rotation_refresh(
    jwks_server: _JwksServer,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    previous = _signing_fixture("key_previous")
    active = _signing_fixture("key_active")
    clock = [time.monotonic()]
    monkeypatch.setattr("stormedo._jwks._monotonic_time", lambda: clock[0])
    jwks_server.state.responses = [[previous.public_jwk], [active.public_jwk]]
    raw_body = b'{"event":"created"}'
    verifier = _verifier(jwks_server)

    verifier.verify_delivery(
        signature=_delivery_token(previous, raw_body),
        request_id=REQUEST_ID,
        expected_url=DESTINATION,
        method=METHOD,
        raw_body=raw_body,
    )
    clock[0] += 30.001

    verified = verifier.verify_delivery(
        signature=_delivery_token(active, raw_body),
        request_id=REQUEST_ID,
        expected_url=DESTINATION,
        method=METHOD,
        raw_body=raw_body,
    )

    assert verified.payload_integrity == "verified"
    assert jwks_server.state.requests == 2
    assert jwks_server.state.if_none_match[1] == '"test-etag"'


def test_verifier_instances_share_cached_signing_keys(
    jwks_server: _JwksServer,
) -> None:
    signing = _signing_fixture("key_active")
    jwks_server.state.responses = [[signing.public_jwk]]
    raw_body = b"payload"
    token = _delivery_token(signing, raw_body)

    for verifier in (_verifier(jwks_server), _verifier(jwks_server)):
        verifier.verify_delivery(
            signature=token,
            request_id=REQUEST_ID,
            expected_url=DESTINATION,
            method=METHOD,
            raw_body=raw_body,
        )

    assert jwks_server.state.requests == 1


@pytest.mark.parametrize(
    "jwks_url",
    (
        "http://keys.example/jwks.json",
        "https://user:secret@keys.example/jwks.json",
        "https://keys.example/jwks.json?tenant=test",
        "https://keys.example/jwks.json#keys",
    ),
)
def test_unsafe_jwks_urls_are_rejected(jwks_url: str) -> None:
    with pytest.raises(TypeError):
        DeliveryVerifier(PROJECT_ID, issuer=ISSUER, jwks_url=jwks_url)


def test_unknown_key_refreshes_are_rate_limited(
    jwks_server: _JwksServer,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    published = _signing_fixture("key_published")
    unknown = _signing_fixture("key_unknown")
    clock = [time.monotonic()]
    monkeypatch.setattr("stormedo._jwks._monotonic_time", lambda: clock[0])
    jwks_server.state.responses = [[published.public_jwk]]
    verifier = _verifier(jwks_server)

    verifier.verify_delivery(
        signature=_delivery_token(published, b"payload"),
        request_id=REQUEST_ID,
        expected_url=DESTINATION,
        method=METHOD,
        raw_body=b"payload",
    )
    clock[0] += 30.001
    unknown_token = _delivery_token(unknown, b"payload")

    for _ in range(2):
        with pytest.raises(DeliveryVerificationError) as raised:
            verifier.authenticate_delivery(
                signature=unknown_token,
                request_id=REQUEST_ID,
                expected_url=DESTINATION,
                method=METHOD,
            )
        assert raised.value.code == "unknown_signing_key"
    assert jwks_server.state.requests == 2


def test_delivery_context_is_matched_exactly(jwks_server: _JwksServer) -> None:
    signing = _signing_fixture("key_active")
    jwks_server.state.responses = [[signing.public_jwk]]
    token = _delivery_token(signing, b"payload")
    verifier = _verifier(jwks_server)
    base_input = {
        "signature": token,
        "request_id": REQUEST_ID,
        "expected_url": DESTINATION,
        "method": METHOD,
    }

    for overrides, code in (
        ({"expected_url": "https://receiver.example.com/other"}, "audience_mismatch"),
        ({"method": "POST"}, "method_mismatch"),
        ({"request_id": "req_other"}, "request_id_mismatch"),
    ):
        with pytest.raises(DeliveryVerificationError) as raised:
            verifier.authenticate_delivery(**(base_input | overrides))
        assert raised.value.code == code

    for claim_overrides, code in (
        ({"iss": "https://other.example"}, "issuer_mismatch"),
        ({"sub": "prj_other"}, "project_mismatch"),
    ):
        mismatched_token = _delivery_token(signing, b"payload", claim_overrides)
        with pytest.raises(DeliveryVerificationError) as raised:
            verifier.authenticate_delivery(
                signature=mismatched_token,
                request_id=REQUEST_ID,
                expected_url=DESTINATION,
                method=METHOD,
            )
        assert raised.value.code == code


def test_expiry_and_body_digest_shape_are_validated_during_authentication(
    jwks_server: _JwksServer,
) -> None:
    signing = _signing_fixture("key_active")
    jwks_server.state.responses = [[signing.public_jwk]]
    verifier = _verifier(jwks_server)
    now = int(time.time())

    expired = _delivery_token(
        signing,
        b"payload",
        {"iat": now - 700, "nbf": now - 760, "exp": now - 61},
    )
    with pytest.raises(DeliveryVerificationError) as raised:
        verifier.authenticate_delivery(
            signature=expired,
            request_id=REQUEST_ID,
            expected_url=DESTINATION,
            method=METHOD,
        )
    assert raised.value.code == "token_expired"

    malformed_digest = _delivery_token(signing, b"payload", {"body_sha256": "invalid"})
    with pytest.raises(DeliveryVerificationError) as raised:
        verifier.authenticate_delivery(
            signature=malformed_digest,
            request_id=REQUEST_ID,
            expected_url=DESTINATION,
            method=METHOD,
        )
    assert raised.value.code == "malformed_body_digest"


def test_delivery_token_profile_and_signature_are_enforced(
    jwks_server: _JwksServer,
) -> None:
    signing = _signing_fixture("key_active")
    jwks_server.state.responses = [[signing.public_jwk]]
    verifier = _verifier(jwks_server)

    wrong_type = _delivery_token(signing, b"payload", header={"typ": "JWT"})
    wrong_version = _delivery_token(signing, b"payload", {"ver": 2})
    valid = _delivery_token(signing, b"payload")
    parts = valid.split(".")
    parts[2] = ("B" if parts[2][0] == "A" else "A") + parts[2][1:]

    for token, code in (
        (wrong_type, "unsupported_token_type"),
        (wrong_version, "unsupported_profile_version"),
        (".".join(parts), "invalid_signature"),
    ):
        with pytest.raises(DeliveryVerificationError) as raised:
            verifier.authenticate_delivery(
                signature=token,
                request_id=REQUEST_ID,
                expected_url=DESTINATION,
                method=METHOD,
            )
        assert raised.value.code == code


def test_untrusted_key_locations_and_oversized_tokens_fail_before_jwks_fetch(
    jwks_server: _JwksServer,
) -> None:
    signing = _signing_fixture("key_active")
    jwks_server.state.responses = [[signing.public_jwk]]
    verifier = _verifier(jwks_server)
    token_with_jku = _delivery_token(
        signing,
        b"payload",
        header={"jku": "https://attacker.example/jwks.json"},
    )

    for token, code in (
        (token_with_jku, "malformed_token"),
        ("a" * (16 * 1024 + 1), "token_too_large"),
    ):
        with pytest.raises(DeliveryVerificationError) as raised:
            verifier.authenticate_delivery(
                signature=token,
                request_id=REQUEST_ID,
                expected_url=DESTINATION,
                method=METHOD,
            )
        assert raised.value.code == code

    assert jwks_server.state.requests == 0


def test_duplicate_claims_are_rejected_after_signature_verification(
    jwks_server: _JwksServer,
) -> None:
    signing = _signing_fixture("key_active")
    jwks_server.state.responses = [[signing.public_jwk]]
    claims = json.dumps(_claims(b"payload"), separators=(",", ":"))
    issuer = f'"iss":{json.dumps(ISSUER)}'
    duplicate_claims = claims.replace(issuer, f"{issuer},{issuer}", 1).encode()
    token = _compact_token(signing, duplicate_claims)

    with pytest.raises(DeliveryVerificationError) as raised:
        _verifier(jwks_server).authenticate_delivery(
            signature=token,
            request_id=REQUEST_ID,
            expected_url=DESTINATION,
            method=METHOD,
        )

    assert raised.value.code == "malformed_token"


def test_async_verifiers_share_cache_and_rate_limit_unknown_keys(
    jwks_server: _JwksServer,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    signing = _signing_fixture("key_active")
    unknown = _signing_fixture("key_unknown")
    clock = [time.monotonic()]
    monkeypatch.setattr("stormedo._jwks._monotonic_time", lambda: clock[0])
    jwks_server.state.responses = [[signing.public_jwk]]
    raw_body = b"payload"

    async def exercise() -> None:
        verifiers = (
            AsyncDeliveryVerifier(PROJECT_ID, issuer=ISSUER, jwks_url=jwks_server.url),
            AsyncDeliveryVerifier(PROJECT_ID, issuer=ISSUER, jwks_url=jwks_server.url),
        )
        deliveries = await asyncio.gather(
            *(
                verifier.verify_delivery(
                    signature=_delivery_token(signing, raw_body),
                    request_id=REQUEST_ID,
                    expected_url=DESTINATION,
                    method=METHOD,
                    raw_body=raw_body,
                )
                for verifier in verifiers
            )
        )
        assert all(delivery.payload_integrity == "verified" for delivery in deliveries)

        clock[0] += 30.001
        unknown_token = _delivery_token(unknown, raw_body)
        for verifier in verifiers:
            with pytest.raises(DeliveryVerificationError) as raised:
                await verifier.authenticate_delivery(
                    signature=unknown_token,
                    request_id=REQUEST_ID,
                    expected_url=DESTINATION,
                    method=METHOD,
                )
            assert raised.value.code == "unknown_signing_key"

    asyncio.run(exercise())
    assert jwks_server.state.requests == 2


def _signing_fixture(kid: str) -> _SigningFixture:
    private_key = Ed25519PrivateKey.generate()
    public_bytes = private_key.public_key().public_bytes(
        serialization.Encoding.Raw, serialization.PublicFormat.Raw
    )
    return _SigningFixture(
        kid,
        private_key,
        {
            "kty": "OKP",
            "crv": "Ed25519",
            "alg": "EdDSA",
            "use": "sig",
            "kid": kid,
            "x": _base64url(public_bytes),
        },
    )


def _delivery_token(
    signing: _SigningFixture,
    raw_body: bytes,
    claim_overrides: dict[str, object] | None = None,
    *,
    header: dict[str, object] | None = None,
) -> str:
    claims = _claims(raw_body)
    claims.update(claim_overrides or {})
    return _compact_token(
        signing,
        json.dumps(claims, separators=(",", ":")).encode(),
        header,
    )


def _compact_token(
    signing: _SigningFixture,
    payload: bytes,
    header_overrides: dict[str, object] | None = None,
) -> str:
    header = {
        "alg": "EdDSA",
        "typ": "stormedo-delivery+jwt",
        "kid": signing.kid,
    }
    header.update(header_overrides or {})
    protected = _base64url(json.dumps(header, separators=(",", ":")).encode())
    encoded_payload = _base64url(payload)
    signing_input = f"{protected}.{encoded_payload}".encode("ascii")
    signature = signing.private_key.sign(signing_input)
    return f"{protected}.{encoded_payload}.{_base64url(signature)}"


def _claims(raw_body: bytes) -> dict[str, object]:
    now = int(time.time())
    return {
        "ver": 1,
        "iss": ISSUER,
        "sub": PROJECT_ID,
        "aud": DESTINATION,
        "jti": REQUEST_ID,
        "iat": now,
        "nbf": now - 60,
        "exp": now + 600,
        "method": METHOD,
        "body_sha256": _base64url(hashlib.sha256(raw_body).digest()),
    }


def _base64url(value: bytes) -> str:
    return base64.urlsafe_b64encode(value).rstrip(b"=").decode("ascii")


def _verifier(jwks_server: _JwksServer) -> DeliveryVerifier:
    return DeliveryVerifier(PROJECT_ID, issuer=ISSUER, jwks_url=jwks_server.url)


def test_backend_generated_delivery_fixtures(jwks_server, monkeypatch):
    from pathlib import Path

    fixture = json.loads(
        (
            Path(__file__).resolve().parents[2]
            / "fixtures/delivery-signature-fixtures.json"
        ).read_text()
    )
    monkeypatch.setattr(time, "time", lambda: fixture["verified_at"])
    jwks_server.state.responses = [fixture["jwks"]["keys"]]
    verifier = DeliveryVerifier(
        fixture["project_id"], issuer=fixture["issuer"], jwks_url=jwks_server.url
    )
    for item in fixture["cases"]:
        args = dict(
            signature=item["signature"],
            request_id=item["request_id"],
            expected_url=fixture["expected_url"],
            method=fixture["method"],
            raw_body=base64.b64decode(item["body_base64"]),
        )
        assert verifier.verify_delivery(**args).payload_integrity == "verified"
        with pytest.raises(DeliveryVerificationError) as error:
            verifier.verify_delivery(**{**args, "raw_body": args["raw_body"] + b"\x01"})
        assert error.value.code == "body_mismatch"
        with pytest.raises(DeliveryVerificationError) as error:
            verifier.verify_delivery(
                **{**args, "expected_url": fixture["expected_url"] + "&changed=1"}
            )
        assert error.value.code == "audience_mismatch"
    monkeypatch.setattr(time, "time", lambda: fixture["verified_at"] + 660)
    with pytest.raises(DeliveryVerificationError) as error:
        verifier.verify_delivery(**args)
    assert error.value.code == "token_expired"


@pytest.mark.parametrize("asynchronous", [False, True])
def test_nested_header_parser_errors_stay_in_verification_contract(
    asynchronous, monkeypatch
):
    # Decoder recursion differs between supported Python versions.
    import stormedo._json as token_json

    def reject_nested(*args, **kwargs):
        raise RecursionError("nested JSON")

    header = (
        '{"alg":"EdDSA","typ":"stormedo-delivery+jwt","kid":"test-key","extra":'
        + "[" * 5500
        + "0"
        + "]" * 5500
        + "}"
    )
    encode = lambda value: base64.urlsafe_b64encode(value).rstrip(b"=").decode()
    token = ".".join([encode(header.encode()), encode(b"{}"), encode(bytes(64))])
    assert len(token) < 16 * 1024
    args = dict(
        signature=token, request_id=REQUEST_ID, expected_url=DESTINATION, method=METHOD
    )

    async def run_async():
        with pytest.raises(DeliveryVerificationError) as error:
            await AsyncDeliveryVerifier(
                PROJECT_ID, jwks_url="http://127.0.0.1:1/keys"
            ).authenticate_delivery(**args)
        return error.value.code

    def run_sync():
        with pytest.raises(DeliveryVerificationError) as error:
            DeliveryVerifier(
                PROJECT_ID, jwks_url="http://127.0.0.1:1/keys"
            ).authenticate_delivery(**args)
        return error.value.code

    # The real input exercises 3.10; the injected decoder failure covers newer interpreters too.
    assert (asyncio.run(run_async()) if asynchronous else run_sync()) in {
        "malformed_token",
        "jwks_unavailable",
    }
    monkeypatch.setattr(token_json.json, "loads", reject_nested)
    assert (
        asyncio.run(run_async()) if asynchronous else run_sync()
    ) == "malformed_token"
