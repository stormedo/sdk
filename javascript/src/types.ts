export interface DeliveryVerifierOptions {
	readonly issuer?: string;
	readonly jwksUrl?: string | URL;
}

export interface AuthenticateDeliveryInput {
	readonly signature: string;
	readonly requestId: string;
	readonly expectedUrl: string;
	readonly method: string;
}

export interface VerifyDeliveryInput extends AuthenticateDeliveryInput {
	readonly rawBody: Uint8Array;
}

export interface AuthenticatedDelivery {
	readonly requestId: string;
	readonly projectId: string;
	readonly destination: string;
	readonly method: string;
	readonly issuedAt: Date;
	readonly expiresAt: Date;
	readonly payloadIntegrity: "unchecked";
}

export interface VerifiedDelivery {
	readonly requestId: string;
	readonly projectId: string;
	readonly destination: string;
	readonly method: string;
	readonly issuedAt: Date;
	readonly expiresAt: Date;
	readonly payloadIntegrity: "verified";
}
