// A JSON invoice for each paid booking, stored in the invoices bucket of an S3-compatible object
// store. The receipt in receipts.ts is a local file; this is the copy that would go to S3.
import { loadProviders } from "./providers.ts";
const { PutObjectCommand } = await loadProviders();
import type { Row } from "./db.ts";
import { s3Client } from "./services.ts";

const s3 = s3Client();
export const invoiceBucket = process.env.INVOICE_BUCKET ?? "invoices";

export async function storeInvoice(booking: Row, paidAt: string): Promise<void> {
  const invoice = {
    booking_id: booking.id,
    amount_cents: Number(booking.amount_cents),
    currency: "usd",
    paid_at: paidAt,
  };
  await s3.send(new PutObjectCommand({
    Bucket: invoiceBucket,
    Key: `${booking.id}.json`,
    Body: JSON.stringify(invoice, null, 2) + "\n",
    ContentType: "application/json",
    Metadata: { "booking-id": String(booking.id) },
  }));
}
