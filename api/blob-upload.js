import crypto from 'node:crypto';
import { generateClientTokenFromReadWriteToken } from '@vercel/blob/client';

// Verifies a Go-issued HMAC upload ticket and mints a scoped Vercel Blob client token (<= 20 MB).
export default async function handler(req, res) {
  if (req.method === 'OPTIONS') {
    res.setHeader('Allow', 'POST, OPTIONS');
    return res.status(204).end();
  }
  if (req.method !== 'POST') {
    res.setHeader('Allow', 'POST, OPTIONS');
    return res.status(405).json({ error: `method not allowed (${req.method})` });
  }
  const rwToken = (process.env.BLOB_READ_WRITE_TOKEN || '').trim();
  if (!rwToken) {
    return res.status(503).json({ error: 'BLOB_READ_WRITE_TOKEN is not configured' });
  }

  let ticket = '';
  try {
    const body = typeof req.body === 'string' ? JSON.parse(req.body) : req.body;
    ticket = String(body?.ticket || '');
  } catch {
    return res.status(400).json({ error: 'invalid JSON body' });
  }

  const dot = ticket.indexOf('.');
  if (dot <= 0) {
    return res.status(403).json({ error: 'invalid ticket format' });
  }
  const payloadB64 = ticket.slice(0, dot);
  const sigHex = ticket.slice(dot + 1);

  const wantHex = crypto.createHmac('sha256', rwToken).update(payloadB64).digest('hex');
  const gotBuf = Buffer.from(sigHex, 'hex');
  const wantBuf = Buffer.from(wantHex, 'hex');
  if (gotBuf.length !== wantBuf.length || !crypto.timingSafeEqual(gotBuf, wantBuf)) {
    return res.status(403).json({ error: 'invalid upload signature' });
  }

  let claim;
  try {
    claim = JSON.parse(Buffer.from(payloadB64, 'base64url').toString('utf8'));
  } catch {
    return res.status(400).json({ error: 'malformed ticket claims' });
  }

  const nowSec = Math.floor(Date.now() / 1000);
  if (!claim?.p || !claim?.exp || nowSec > Number(claim.exp)) {
    return res.status(403).json({ error: 'upload ticket expired' });
  }

  try {
    const clientToken = await generateClientTokenFromReadWriteToken({
      token: rwToken,
      pathname: String(claim.p),
      maximumSizeInBytes: Number(claim.max) || 20 * 1024 * 1024,
      allowedContentTypes: Array.isArray(claim.types) ? claim.types : undefined,
      validUntil: Number(claim.exp) * 1000,
      addRandomSuffix: false,
    });
    return res.status(200).json({ clientToken });
  } catch (err) {
    return res.status(500).json({ error: err?.message || 'failed to mint client token' });
  }
}
