// pop.js — 浏览器侧密钥生成与公钥持有证明（CL2 / CL58 / U2 / U21）。
//
// 手写 ES 模块，只用 Web Crypto API，零构建、无 npm、无第三方库。
// 私钥存 IndexedDB 且**永不出浏览器**；提交的只有 SPKI 公钥 PEM 与签名。
//
// PoP 构造（CL2 唯一登记处）：
//   digest        = SHA-256(email ‖ public_key_pem ‖ nonce)   // 32 字节
//   pop_signature = RSASSA-PKCS1-v1_5 / SHA-256 对 digest 签名
// 服务端按双重哈希 SHA256(SHA256(email ‖ pem ‖ nonce)) 验签；不含 user_id。
// challenge nonce 由 GETDEL 单次消耗（U2），任何失败重试都必须重新取 challenge。

const DB_NAME = "ceramic-trade-keys";
const STORE = "private-keys";
const ALG = { name: "RSASSA-PKCS1-v1_5", modulusLength: 2048, publicExponent: new Uint8Array([1, 0, 1]), hash: "SHA-256" };

function openDB() {
  return new Promise((resolve, reject) => {
    const req = indexedDB.open(DB_NAME, 1);
    req.onupgradeneeded = () => req.result.createObjectStore(STORE);
    req.onsuccess = () => resolve(req.result);
    req.onerror = () => reject(req.error);
  });
}

async function idbPut(key, value) {
  const db = await openDB();
  return new Promise((resolve, reject) => {
    const tx = db.transaction(STORE, "readwrite");
    tx.objectStore(STORE).put(value, key);
    tx.oncomplete = () => { db.close(); resolve(); };
    tx.onerror = () => { db.close(); reject(tx.error); };
  });
}

async function idbGet(key) {
  const db = await openDB();
  return new Promise((resolve, reject) => {
    const tx = db.transaction(STORE, "readonly");
    const req = tx.objectStore(STORE).get(key);
    req.onsuccess = () => { db.close(); resolve(req.result ?? null); };
    req.onerror = () => { db.close(); reject(req.error); };
  });
}

/** ArrayBuffer → 标准 base64（带 padding）。 */
function toBase64(buf) {
  const bytes = new Uint8Array(buf);
  let bin = "";
  for (const b of bytes) bin += String.fromCharCode(b);
  return btoa(bin);
}

/** SPKI DER → PEM（注册与补发提交的 public_key_pem 形态）。 */
export function spkiToPem(spki) {
  const b64 = toBase64(spki);
  const lines = b64.match(/.{1,64}/g) ?? [];
  return `-----BEGIN PUBLIC KEY-----\n${lines.join("\n")}\n-----END PUBLIC KEY-----\n`;
}

/** 取 challenge（每次注册/补发/重试都必须重新取，nonce 单次消耗）。 */
export async function fetchChallenge() {
  const resp = await fetch("/api/v1/auth/challenge", { headers: { Accept: "application/json" } });
  if (!resp.ok) throw new Error(`challenge failed: ${resp.status}`);
  return resp.json(); // {nonce_id, nonce}
}

/**
 * 生成 RSA 2048 密钥对并计算 PoP。
 * @param {string} email 注册邮箱（补发时为当前用户邮箱）
 * @param {string} storeKey IndexedDB 键（注册用 email，补发用 user_id）
 * @returns {Promise<{public_key_pem: string, nonce_id: string, pop_signature: string}>}
 */
export async function createPoP(email, storeKey) {
  const { nonce_id: nonceId, nonce } = await fetchChallenge();
  const pair = await crypto.subtle.generateKey(ALG, false, ["sign", "verify"]);
  const spki = await crypto.subtle.exportKey("spki", pair.publicKey);
  const pem = spkiToPem(spki);

  const enc = new TextEncoder();
  const material = concat(enc.encode(email), enc.encode(pem), enc.encode(nonce));
  const digest = await crypto.subtle.digest("SHA-256", material);
  // hash 为 WebCrypto 必填参数，省略即 TypeError（CL2）。
  const sig = await crypto.subtle.sign({ name: "RSASSA-PKCS1-v1_5", hash: "SHA-256" }, pair.privateKey, digest);

  // 私钥不可导出（extractable=false），以 CryptoKey 形态存 IndexedDB。
  await idbPut(storeKey, pair.privateKey);

  return { public_key_pem: pem, nonce_id: nonceId, pop_signature: toBase64(sig) };
}

/** 补发证书：重新生成密钥对，新私钥替换旧私钥（CL58）。 */
export async function reissuePoP(email, userId) {
  return createPoP(email, userId);
}

/** 读取本地私钥用于合同签章（CT3：对 document_hash 的 32 字节签名）。 */
export async function loadPrivateKey(storeKey) {
  return idbGet(storeKey);
}

/** 对 32 字节 document_hash 签名，返回标准 base64（CT3 / CT8）。 */
export async function signDocumentHash(privateKey, hashBytes) {
  const sig = await crypto.subtle.sign({ name: "RSASSA-PKCS1-v1_5", hash: "SHA-256" }, privateKey, hashBytes);
  return toBase64(sig);
}

function concat(...arrays) {
  const total = arrays.reduce((n, a) => n + a.length, 0);
  const out = new Uint8Array(total);
  let off = 0;
  for (const a of arrays) { out.set(a, off); off += a.length; }
  return out;
}