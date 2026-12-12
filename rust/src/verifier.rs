use crate::{
    Error, Transport,
    client::{API, append, base_url},
    jwks,
};
use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD};
use ed25519_dalek::Signature;
use http::HeaderMap;
use serde::de::{self, Deserializer, MapAccess, Visitor};
use serde_json::{Map, Value};
use sha2::{Digest, Sha256};
use std::{fmt, net::IpAddr, sync::Arc};
use subtle::ConstantTimeEq;
use time::OffsetDateTime;
use url::Url;

/// Reason for rejecting a signed delivery. Display renders the stable verification code.
#[derive(Clone, Copy, Debug, PartialEq, Eq, thiserror::Error)]
#[non_exhaustive]
pub enum VerificationError {
    #[error("missing_header")]
    MissingHeader,
    #[error("duplicated_header")]
    DuplicatedHeader,
    #[error("malformed_header")]
    MalformedHeader,
    #[error("malformed_token")]
    MalformedToken,
    #[error("token_too_large")]
    TokenTooLarge,
    #[error("unsupported_algorithm")]
    UnsupportedAlgorithm,
    #[error("unsupported_token_type")]
    UnsupportedTokenType,
    #[error("unsupported_profile_version")]
    UnsupportedProfileVersion,
    #[error("jwks_unavailable")]
    JwksUnavailable,
    #[error("invalid_jwks")]
    InvalidJwks,
    #[error("unknown_signing_key")]
    UnknownSigningKey,
    #[error("invalid_signature")]
    InvalidSignature,
    #[error("issuer_mismatch")]
    IssuerMismatch,
    #[error("project_mismatch")]
    ProjectMismatch,
    #[error("audience_mismatch")]
    AudienceMismatch,
    #[error("method_mismatch")]
    MethodMismatch,
    #[error("request_id_mismatch")]
    RequestIdMismatch,
    #[error("token_not_yet_valid")]
    TokenNotYetValid,
    #[error("token_expired")]
    TokenExpired,
    #[error("malformed_body_digest")]
    MalformedBodyDigest,
    #[error("body_mismatch")]
    BodyMismatch,
}
use VerificationError::*;

/// Prefer the full header map. Use explicit values only after rejecting duplicates.
#[derive(Clone, Copy)]
pub enum DeliveryHeaders<'a> {
    Headers(&'a HeaderMap),
    Values {
        signature: &'a str,
        request_id: &'a str,
    },
}

fn single<'a>(headers: &'a HeaderMap, name: &str) -> Result<&'a str, VerificationError> {
    let mut values = headers.get_all(name).iter();
    let value = values.next().ok_or(MissingHeader)?;
    if values.next().is_some() || value.as_bytes().contains(&b',') {
        return Err(DuplicatedHeader);
    }
    if value.is_empty() {
        return Err(MissingHeader);
    }
    value.to_str().map_err(|_| MalformedHeader)
}

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum PayloadIntegrity {
    Unchecked,
    Verified,
}

/// Authenticated context with Unix-second timestamps. Check payload integrity before acting on the body.
#[derive(Debug)]
pub struct Delivery {
    pub request_id: String,
    pub project_id: String,
    pub destination: String,
    pub method: String,
    pub issued_at: i64,
    pub expires_at: i64,
    pub payload_integrity: PayloadIntegrity,
}

/// Verifies incoming deliveries against keys fetched from the trusted project endpoint.
#[derive(Clone)]
pub struct DeliveryVerifier {
    project_id: String,
    issuer: String,
    url: Url,
    transport: Arc<dyn Transport>,
    custom: bool,
    now: fn() -> i64,
}

impl DeliveryVerifier {
    /// Use the production issuer and Tokio transport. Supply a project ID, never an API token.
    #[cfg(feature = "reqwest")]
    pub fn new(project_id: &str) -> Result<Self, Error> {
        let mut verifier =
            Self::with_transport(project_id, Arc::new(crate::ReqwestTransport::new()?))?;
        verifier.custom = false;
        Ok(verifier)
    }
    /// Use the supplied transport for public signing key fetches only.
    pub fn with_transport(project_id: &str, transport: Arc<dyn Transport>) -> Result<Self, Error> {
        let url = append(
            base_url(API)?,
            &["projects", project_id, "delivery-signing-keys", "jwks.json"],
        )?;
        Ok(Self {
            project_id: project_id.into(),
            issuer: API.into(),
            url,
            transport,
            custom: true,
            now: || OffsetDateTime::now_utc().unix_timestamp(),
        })
    }
    /// Override the trusted issuer and key endpoint together for a self-hosted service.
    pub fn with_endpoints(mut self, issuer: &str, jwks_url: &str) -> Result<Self, Error> {
        let url = base_url(jwks_url)?;
        let loopback = match url.host() {
            Some(url::Host::Domain("localhost")) => true,
            Some(url::Host::Ipv4(ip)) => IpAddr::V4(ip).is_loopback(),
            Some(url::Host::Ipv6(ip)) => IpAddr::V6(ip).is_loopback(),
            _ => false,
        };
        if issuer.is_empty() || (url.scheme() != "https" && !loopback) {
            return Err(Error::input("Expected an issuer and a secure JWKS URL"));
        }
        self.url = url;
        self.issuer = issuer.into();
        Ok(self)
    }

    /// Authenticate the signed request context without checking the payload.
    pub async fn authenticate_delivery(
        &self,
        headers: DeliveryHeaders<'_>,
        expected_url: &str,
        method: &str,
    ) -> Result<Delivery, VerificationError> {
        Ok(self.authenticate(headers, expected_url, method).await?.0)
    }
    /// Authenticate the context and the exact bytes received before body parsing.
    pub async fn verify_delivery(
        &self,
        headers: DeliveryHeaders<'_>,
        expected_url: &str,
        method: &str,
        body: &[u8],
    ) -> Result<Delivery, VerificationError> {
        let (mut delivery, digest) = self.authenticate(headers, expected_url, method).await?;
        if !bool::from(Sha256::digest(body).as_slice().ct_eq(&digest)) {
            return Err(BodyMismatch);
        }
        delivery.payload_integrity = PayloadIntegrity::Verified;
        Ok(delivery)
    }

    async fn authenticate(
        &self,
        headers: DeliveryHeaders<'_>,
        expected_url: &str,
        method: &str,
    ) -> Result<(Delivery, Vec<u8>), VerificationError> {
        let (token, request_id) = match headers {
            DeliveryHeaders::Headers(map) => (
                single(map, "stormedo-signature")?,
                single(map, "stormedo-request-id")?,
            ),
            DeliveryHeaders::Values {
                signature,
                request_id,
            } => (signature, request_id),
        };
        if token.is_empty() || request_id.is_empty() {
            return Err(MissingHeader);
        }
        if token.len() > 16384 {
            return Err(TokenTooLarge);
        }
        if request_id.len() > 255 {
            return Err(MalformedHeader);
        }
        let (signed, signature) = token.rsplit_once('.').ok_or(MalformedToken)?;
        let (header, claims) = signed.split_once('.').ok_or(MalformedToken)?;
        for part in [header, claims, signature] {
            if part.is_empty()
                || !part
                    .bytes()
                    .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
            {
                return Err(MalformedToken);
            }
        }
        let header = token_object(header)?;
        if header.get("alg").and_then(Value::as_str) != Some("EdDSA") {
            return Err(UnsupportedAlgorithm);
        }
        if header.get("typ").and_then(Value::as_str) != Some("stormedo-delivery+jwt") {
            return Err(UnsupportedTokenType);
        }
        if ["jku", "jwk", "x5u", "x5c", "crit", "b64"]
            .iter()
            .any(|k| header.contains_key(*k))
        {
            return Err(MalformedToken);
        }
        let kid = header
            .get("kid")
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty())
            .ok_or(MalformedToken)?;
        let scope = self.custom.then(|| Arc::downgrade(&self.transport));
        let cache = jwks::shared(&self.url, scope);
        let key = cache.key(&self.url, self.transport.as_ref(), kid).await?;
        let signature = URL_SAFE_NO_PAD
            .decode(signature)
            .map_err(|_| InvalidSignature)?;
        let signature = Signature::from_slice(&signature).map_err(|_| InvalidSignature)?;
        key.verify_strict(signed.as_bytes(), &signature)
            .map_err(|_| InvalidSignature)?;

        let claims = token_object(claims)?;
        let integer = |k: &str| {
            claims
                .get(k)
                .and_then(Value::as_f64)
                .filter(|v| v.fract() == 0.0 && v.abs() <= 9_007_199_254_740_991.0)
                .map(|v| v as i64)
                .ok_or(MalformedToken)
        };
        let string = |k: &str| claims.get(k).and_then(Value::as_str).ok_or(MalformedToken);
        if integer("ver")? != 1 {
            return Err(UnsupportedProfileVersion);
        }
        let (iss, sub, aud, jti) = (
            string("iss")?,
            string("sub")?,
            string("aud")?,
            string("jti")?,
        );
        let (iat, nbf, exp) = (integer("iat")?, integer("nbf")?, integer("exp")?);
        let (verb, hash) = (string("method")?, string("body_sha256")?);
        if iss != self.issuer {
            return Err(IssuerMismatch);
        }
        if sub != self.project_id {
            return Err(ProjectMismatch);
        }
        if aud != expected_url {
            return Err(AudienceMismatch);
        }
        if verb != method.to_ascii_uppercase() {
            return Err(MethodMismatch);
        }
        if jti != request_id {
            return Err(RequestIdMismatch);
        }
        let now = (self.now)();
        if iat > now + 60 || nbf > now + 60 {
            return Err(TokenNotYetValid);
        }
        if exp <= now - 60 {
            return Err(TokenExpired);
        }
        let digest = URL_SAFE_NO_PAD
            .decode(hash)
            .map_err(|_| MalformedBodyDigest)?;
        if digest.len() != 32 {
            return Err(MalformedBodyDigest);
        }
        Ok((
            Delivery {
                request_id: jti.into(),
                project_id: sub.into(),
                destination: aud.into(),
                method: verb.into(),
                issued_at: iat,
                expires_at: exp,
                payload_integrity: PayloadIntegrity::Unchecked,
            },
            digest,
        ))
    }
}

fn token_object(encoded: &str) -> Result<Map<String, Value>, VerificationError> {
    struct UniqueFields;
    impl<'de> Visitor<'de> for UniqueFields {
        type Value = Map<String, Value>;
        fn expecting(&self, f: &mut fmt::Formatter) -> fmt::Result {
            f.write_str("a token object")
        }
        fn visit_map<M: MapAccess<'de>>(self, mut map: M) -> Result<Self::Value, M::Error> {
            let mut out = Map::new();
            while let Some((key, value)) = map.next_entry()? {
                if out.insert(key, value).is_some() {
                    return Err(de::Error::custom("duplicate field"));
                }
            }
            Ok(out)
        }
    }
    let bytes = URL_SAFE_NO_PAD
        .decode(encoded)
        .map_err(|_| MalformedToken)?;
    let mut de = serde_json::Deserializer::from_slice(&bytes);
    let object = de
        .deserialize_map(UniqueFields)
        .map_err(|_| MalformedToken)?;
    de.end().map_err(|_| MalformedToken)?;
    Ok(object)
}

#[cfg(test)]
#[path = "../tests/support/verifier.rs"]
mod tests;
