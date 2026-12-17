// The official SDKs, from the bundle build-providers.mjs prepares at install time when it is still
// valid, otherwise straight from node_modules. The bundle is optional: a missing, unreadable or
// outdated one falls back to the installed packages, so editing a checkout never runs an obsolete
// bundle and never stops the app from starting.
import { createHash } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";
import * as nodeModule from "node:module";
import { fileURLToPath } from "node:url";
import type Stripe from "stripe";
import type twilio from "twilio";
import type { Resend } from "resend";
import type { S3Client, PutObjectCommand } from "@aws-sdk/client-s3";

type Providers = { Stripe: typeof Stripe; twilio: typeof twilio; Resend: typeof Resend;
  S3Client: typeof S3Client; PutObjectCommand: typeof PutObjectCommand };
const require = nodeModule.createRequire(import.meta.url);
let loaded: Promise<Providers> | undefined;

export function loadProviders(): Promise<Providers> {
  return loaded ??= load();
}

async function load(): Promise<Providers> {
  const bundle = preparedBundle();
  if (bundle) {
    try {
      return require(bundle) as Providers;
    } catch {
      // Removed or replaced by an installation running right now: use the packages.
    }
  }
  const [stripe, sms, mail, s3] = await Promise.all([
    import("stripe"), import("twilio"), import("resend"), import("@aws-sdk/client-s3"),
  ]);
  return { Stripe: stripe.default, twilio: sms.default, Resend: mail.Resend,
    S3Client: s3.S3Client, PutObjectCommand: s3.PutObjectCommand };
}

// preparedBundle returns the bundle's path while every input it was built from (the lockfiles and
// the build script, as its manifest lists them) is unchanged, and undefined otherwise.
function preparedBundle(): string | undefined {
  const root = new URL("../", import.meta.url);
  const directory = new URL(".providers/", root);
  try {
    const manifest = JSON.parse(readFileSync(new URL("manifest.json", directory), "utf8"));
    const inputs: Record<string, string> = manifest.inputs;
    if (typeof inputs?.["build-providers.mjs"] !== "string" || typeof manifest.bundle !== "string") {
      return undefined;
    }
    for (const [name, digest] of Object.entries(inputs)) {
      if (createHash("sha256").update(readFileSync(new URL(name, root))).digest("hex") !== digest) {
        return undefined;
      }
    }
    const bundle = fileURLToPath(new URL(manifest.bundle, directory));
    return existsSync(bundle) ? bundle : undefined;
  } catch {
    return undefined;
  }
}
