// WaTunnel Termux Local HTTP Proxy over WhatsApp (Baileys).
// Terminates HTTP requests locally on 127.0.0.1:8080 and tunnels them as
// gzipped !WTUN_REQ: / !WTUN_RES: / !WTUN_FILE: frames to your home exit node.

const http = require("http");
const zlib = require("zlib");
const path = require("path");
const os = require("os");
const fs = require("fs");
const crypto = require("crypto");
const { default: makeWASocket, useMultiFileAuthState, DisconnectReason, downloadMediaMessage } = require("@whiskeysockets/baileys");

const PORT = parseInt(process.env.WATUNNEL_LOCAL_PORT || "8080", 10);
const AUTH_DIR = path.join(os.homedir(), ".watunnel", "auth_info");
const pending = new Map(); // reqId -> { resolve, reject, timer }

let sock = null;
let targetJid = process.env.WATUNNEL_TARGET_JID || "";

function unwrap(mObj) {
    let cur = mObj;
    for (let i = 0; i < 4 && cur; i++) {
        const next = cur.ephemeralMessage?.message || cur.documentWithCaptionMessage?.message || cur.viewOnceMessage?.message;
        if (next) cur = next; else break;
    }
    return cur || mObj;
}

async function startWhatsApp() {
    fs.mkdirSync(AUTH_DIR, { recursive: true });
    const { state, saveCreds } = await useMultiFileAuthState(AUTH_DIR);
    sock = makeWASocket({
        auth: state,
        printQRInTerminal: true,
        markOnlineOnConnect: false,
        syncFullHistory: false,
        logger: require("pino")({ level: "silent" }),
    });
    sock.ev.on("creds.update", saveCreds);
    sock.ev.on("connection.update", ({ connection, lastDisconnect }) => {
        if (connection === "open") {
            const rawUser = sock?.user?.id || "";
            if (!targetJid && rawUser) {
                targetJid = `${rawUser.split(":")[0].split("@")[0]}@s.whatsapp.net`;
            }
            console.log(`[WaTunnel] WhatsApp connected (target=${targetJid})`);
        } else if (connection === "close") {
            const code = lastDisconnect?.error?.output?.statusCode;
            if (code !== DisconnectReason.loggedOut) setTimeout(startWhatsApp, 2500);
        }
    });

    sock.ev.on("messages.upsert", async ({ messages }) => {
        for (const msg of messages || []) {
            if (!msg?.message) continue;
            const inner = unwrap(msg.message);
            const doc = inner.documentMessage;
            const cap = (doc?.caption || "").trim();
            if (doc && cap.startsWith("!WTUN_FILE:")) {
                try {
                    const meta = JSON.parse(cap.slice("!WTUN_FILE:".length).trim());
                    const waiter = pending.get(meta.id);
                    if (!waiter) continue;
                    const buf = await downloadMediaMessage(msg, "buffer", {});
                    const obj = JSON.parse(zlib.gunzipSync(buf).toString("utf8"));
                    clearTimeout(waiter.timer);
                    pending.delete(meta.id);
                    waiter.resolve(obj);
                } catch (e) {
                    console.error("[WaTunnel] file decode error:", e.message);
                }
                continue;
            }
            const text = (inner.conversation || inner.extendedTextMessage?.text || "").trim();
            if (text.startsWith("!WTUN_RES:")) {
                try {
                    const env = JSON.parse(text.slice("!WTUN_RES:".length).trim());
                    const waiter = pending.get(env.id);
                    if (!waiter) continue;
                    const obj = JSON.parse(zlib.gunzipSync(Buffer.from(env.gz_b64, "base64")).toString("utf8"));
                    clearTimeout(waiter.timer);
                    pending.delete(env.id);
                    waiter.resolve(obj);
                } catch (e) {
                    console.error("[WaTunnel] inline decode error:", e.message);
                }
            }
        }
    });
}

function sendTunnelRequest(spec, timeoutMs = 45000) {
    return new Promise(async (resolve, reject) => {
        if (!sock || !targetJid) return reject(new Error("WhatsApp not connected"));
        const id = crypto.randomBytes(4).toString("hex");
        const timer = setTimeout(() => {
            pending.delete(id);
            reject(new Error("WaTunnel request timed out"));
        }, timeoutMs);
        pending.set(id, { resolve, reject, timer });
        try {
            await sock.sendMessage(targetJid, { text: "!WTUN_REQ:" + JSON.stringify({ id, ...spec }) });
        } catch (err) {
            clearTimeout(timer);
            pending.delete(id);
            reject(err);
        }
    });
}

const server = http.createServer((req, res) => {
    const chunks = [];
    req.on("data", (c) => chunks.push(c));
    req.on("end", async () => {
        try {
            const bodyBuf = Buffer.concat(chunks);
            const result = await sendTunnelRequest({
                kind: "http",
                method: req.method,
                url: req.url,
                headers: req.headers,
                body_b64: bodyBuf.length ? bodyBuf.toString("base64") : "",
            });
            const outBody = result.body_b64 ? Buffer.from(result.body_b64, "base64") : Buffer.alloc(0);
            res.writeHead(result.status || 200, { "Content-Type": result.headers?.["Content-Type"] || "application/octet-stream" });
            res.end(outBody);
        } catch (err) {
            res.writeHead(502, { "Content-Type": "text/plain" });
            res.end("WaTunnel Proxy Error: " + err.message);
        }
    });
});

server.listen(PORT, "127.0.0.1", () => {
    console.log(`[WaTunnel] Local HTTP proxy listening on http://127.0.0.1:${PORT}`);
    startWhatsApp();
});
