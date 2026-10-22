from __future__ import annotations

from typing import Literal

DeliveryVerificationErrorCode = Literal[
    "missing_header",
    "duplicated_header",
    "malformed_header",
    "malformed_token",
    "token_too_large",
    "unsupported_algorithm",
    "unsupported_token_type",
    "unsupported_profile_version",
    "jwks_unavailable",
    "invalid_jwks",
    "unknown_signing_key",
    "invalid_signature",
    "issuer_mismatch",
    "project_mismatch",
    "audience_mismatch",
    "method_mismatch",
    "request_id_mismatch",
    "token_not_yet_valid",
    "token_expired",
    "malformed_body_digest",
    "body_mismatch",
]

_VERIFICATION_MESSAGES: dict[DeliveryVerificationErrorCode, str] = {
    "missing_header": "A required Stormedo delivery header is missing.",
    "duplicated_header": "A Stormedo delivery header was provided more than once.",
    "malformed_header": "A Stormedo delivery header is malformed or oversized.",
    "malformed_token": "The Stormedo delivery token is malformed.",
    "token_too_large": "The Stormedo delivery token exceeds the supported size.",
    "unsupported_algorithm": "The Stormedo delivery token uses an unsupported algorithm.",
    "unsupported_token_type": "The Stormedo delivery token has an unsupported type.",
    "unsupported_profile_version": "The Stormedo delivery token has an unsupported profile version.",
    "jwks_unavailable": "Stormedo delivery verification keys are unavailable.",
    "invalid_jwks": "Stormedo delivery verification keys are invalid.",
    "unknown_signing_key": "The Stormedo delivery signing key is unknown.",
    "invalid_signature": "The Stormedo delivery signature is invalid.",
    "issuer_mismatch": "The Stormedo delivery issuer does not match.",
    "project_mismatch": "The Stormedo delivery project does not match.",
    "audience_mismatch": "The Stormedo delivery destination does not match.",
    "method_mismatch": "The Stormedo delivery method does not match.",
    "request_id_mismatch": "The Stormedo delivery request ID does not match.",
    "token_not_yet_valid": "The Stormedo delivery token is not yet valid.",
    "token_expired": "The Stormedo delivery token has expired.",
    "malformed_body_digest": "The Stormedo delivery body digest is malformed.",
    "body_mismatch": "The Stormedo delivery body does not match the signed digest.",
}


class StormedoError(Exception):
    def __init__(
        self,
        message: str,
        *,
        code: str,
        status: int | None = None,
        request_id: str | None = None,
        details: object | None = None,
    ) -> None:
        super().__init__(message)
        self.code = code
        self.status = status
        self.request_id = request_id
        self.details = details


class DeliveryVerificationError(Exception):
    def __init__(self, code: DeliveryVerificationErrorCode) -> None:
        super().__init__(_VERIFICATION_MESSAGES[code])
        self.code = code


def verification_error(
    code: DeliveryVerificationErrorCode,
) -> DeliveryVerificationError:
    return DeliveryVerificationError(code)
