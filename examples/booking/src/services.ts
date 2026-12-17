// Third-party clients. Each reads its endpoint from the environment, so it can be pointed at a fake.
import type StripeSDK from "stripe";
import type { Resend as ResendSDK } from "resend";
import type { S3Client as S3ClientSDK } from "@aws-sdk/client-s3";
import { loadProviders } from "./providers.ts";
const { S3Client, Resend, Stripe, twilio } = await loadProviders();
export const validateSMSRequest: typeof twilio.validateRequest = (...args) => twilio.validateRequest(...args);

export function stripeClient(): StripeSDK {
  const base = new URL(process.env.STRIPE_API_BASE ?? "https://api.stripe.com");
  const protocol = base.protocol === "http:" ? "http" : "https";
  return new Stripe(process.env.STRIPE_SECRET_KEY ?? "sk_test_missing", {
    host: base.hostname,
    port: Number(base.port || (protocol === "http" ? 80 : 443)),
    protocol,
  });
}

// The Resend SDK reads RESEND_BASE_URL itself.
export function mailClient(): ResendSDK {
  return new Resend(process.env.RESEND_API_KEY ?? "re_missing");
}

// The Twilio SDK has no base-URL setting. Its documented extension point is a custom HTTP client, so
// this one sends the SDK's requests to TWILIO_API_BASE when it is set. The SDK itself is unmodified.
class BaseUrlClient extends twilio.RequestClient {
  base: URL;
  constructor(base: string) {
    super();
    this.base = new URL(base);
  }
  request(opts: { uri: string }): Promise<any> {
    const uri = new URL(opts.uri);
    uri.protocol = this.base.protocol;
    uri.host = this.base.host;
    return super.request({ ...opts, uri: uri.href } as any);
  }
}

export const smsAuthToken = process.env.TWILIO_AUTH_TOKEN ?? "missing";

export function smsClient(): ReturnType<typeof twilio> {
  const base = process.env.TWILIO_API_BASE;
  return twilio(process.env.TWILIO_ACCOUNT_SID ?? "ACmissing", smsAuthToken, base ? { httpClient: new BaseUrlClient(base) } : {});
}

export const smsFrom = process.env.TWILIO_FROM ?? "+15005550006";

// S3_ENDPOINT points the official AWS SDK at an S3-compatible store, such as doppel's fake, which
// is addressed path-style. Without it the client uses AWS.
export function s3Client(): S3ClientSDK {
  const endpoint = process.env.S3_ENDPOINT || undefined;
  return new S3Client({ endpoint, forcePathStyle: Boolean(endpoint), region: process.env.AWS_REGION ?? "us-east-1" });
}

// SMTP_HOST sends mail over SMTP with nodemailer instead of through Resend: one connection per
// message, TLS off, as for a local relay such as doppel's fake SMTP server. Without it, undefined.
export async function smtpTransport() {
  if (!process.env.SMTP_HOST) return undefined;
  const { default: nodemailer } = await import("nodemailer");
  const user = process.env.SMTP_USER;
  return nodemailer.createTransport({
    host: process.env.SMTP_HOST, port: Number(process.env.SMTP_PORT ?? 25), secure: false, ignoreTLS: true,
    auth: user ? { user, pass: process.env.SMTP_PASSWORD ?? "" } : undefined,
  });
}

export const mailFrom = process.env.MAIL_FROM ?? "Booking <bookings@example.com>";
