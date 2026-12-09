"""WaTunnel Exit Node (Home Fiber / T450).

Receives batched, gzipped HTTP/DNS/TCP requests over WhatsApp (!WTUN_REQ:) via WAHA,
executes them on the home network, compresses responses, and sends them back over
WhatsApp (!WTUN_RES: or single-file .gz document via /api/sendFile).
"""
import base64
import gzip
import json
import os
import socket
import urllib.error
import urllib.request
from flask import Flask, jsonify, request

app = Flask(__name__)

WAHA_URL = os.environ.get("WAHA_URL", "http://localhost:3001").rstrip("/")
WAHA_API_KEY = os.environ.get("WAHA_API_KEY", "")
WAHA_SESSION = os.environ.get("WAHA_SESSION", "default")
OWNER_CHAT_ID = os.environ.get("OWNER_CHAT_ID", "")
PORT = int(os.environ.get("WATUNNEL_PORT", "5065"))
MAX_INLINE_BYTES = 18000  # Above this, send as a single .gz document via WAHA sendFile

_SEEN_IDS = set()


def _load_dotenv(path=".env"):
    if not os.path.isfile(path):
        return
    for line in open(path, "r", encoding="utf-8"):
        s = line.strip()
        if not s or s.startswith("#") or "=" not in s:
            continue
        k, v = s.split("=", 1)
        os.environ.setdefault(k.strip(), v.strip().strip('"').strip("'"))


def send_text(chat_id, text):
    data = json.dumps({"session": WAHA_SESSION, "chatId": chat_id, "text": text}).encode("utf-8")
    req = urllib.request.Request(
        f"{WAHA_URL}/api/sendText",
        data=data,
        headers={"Content-Type": "application/json", "X-Api-Key": WAHA_API_KEY},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=20) as r:
        return r.status


def send_gz_file(chat_id, req_id, gz_bytes):
    b64 = base64.b64encode(gz_bytes).decode("ascii")
    caption = "!WTUN_FILE:" + json.dumps({"id": req_id, "bytes": len(gz_bytes)})
    data = json.dumps({
        "session": WAHA_SESSION,
        "chatId": chat_id,
        "caption": caption,
        "file": {
            "mimetype": "application/gzip",
            "filename": f"wtun_{req_id}.bin.gz",
            "data": b64,
        },
    }).encode("utf-8")
    req = urllib.request.Request(
        f"{WAHA_URL}/api/sendFile",
        data=data,
        headers={"Content-Type": "application/json", "X-Api-Key": WAHA_API_KEY},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=30) as r:
        return r.status


def handle_http_req(spec):
    url = spec.get("url", "")
    method = (spec.get("method") or "GET").upper()
    headers = spec.get("headers") or {"User-Agent": "WaTunnel/0.1"}
    body_b64 = spec.get("body_b64")
    body = base64.b64decode(body_b64) if body_b64 else None
    req = urllib.request.Request(url, data=body, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=20) as resp:
            raw = resp.read(2 * 1024 * 1024)  # 2 MB cap per request
            return {
                "status": resp.status,
                "headers": dict(resp.headers.items()),
                "body_b64": base64.b64encode(raw).decode("ascii"),
            }
    except urllib.error.HTTPError as e:
        raw = e.read(512 * 1024)
        return {
            "status": e.code,
            "headers": dict(e.headers.items()) if e.headers else {},
            "body_b64": base64.b64encode(raw).decode("ascii"),
        }
    except Exception as exc:
        return {"status": 502, "error": str(exc), "body_b64": ""}


def handle_dns_req(spec):
    host = spec.get("host", "")
    try:
        ips = list({ai[4][0] for ai in socket.getaddrinfo(host, None)})
        return {"host": host, "ips": ips}
    except Exception as exc:
        return {"host": host, "ips": [], "error": str(exc)}


@app.route("/", methods=["GET"])
def health():
    return jsonify({"status": "running", "service": "WaTunnel-ExitNode", "port": PORT})


@app.route("/webhook", methods=["POST"])
def webhook():
    data = request.get_json(silent=True) or {}
    payload = data.get("payload") or {}
    chat_id = payload.get("from") or ""
    body = (payload.get("body") or "").strip()

    if not body.startswith("!WTUN_REQ:") or not chat_id:
        return jsonify({"ok": True})
    if OWNER_CHAT_ID and chat_id != OWNER_CHAT_ID:
        return jsonify({"ok": True, "ignored": "unauthorized"})

    try:
        spec = json.loads(body[len("!WTUN_REQ:"):].strip())
    except Exception as exc:
        return jsonify({"ok": False, "error": str(exc)}), 400

    req_id = spec.get("id") or ""
    if not req_id or req_id in _SEEN_IDS:
        return jsonify({"ok": True, "dedup": True})
    _SEEN_IDS.add(req_id)
    if len(_SEEN_IDS) > 500:
        _SEEN_IDS.clear()

    kind = spec.get("kind", "http")
    result = handle_dns_req(spec) if kind == "dns" else handle_http_req(spec)
    res_obj = {"id": req_id, "kind": kind, **result}
    gz_bytes = gzip.compress(json.dumps(res_obj).encode("utf-8"), compresslevel=6)

    if len(gz_bytes) <= MAX_INLINE_BYTES:
        pkt = "!WTUN_RES:" + json.dumps({
            "id": req_id,
            "gz_b64": base64.b64encode(gz_bytes).decode("ascii"),
        })
        send_text(chat_id, pkt)
    else:
        send_gz_file(chat_id, req_id, gz_bytes)

    return jsonify({"ok": True, "id": req_id, "bytes": len(gz_bytes)})


if __name__ == "__main__":
    _load_dotenv()
    WAHA_URL = os.environ.get("WAHA_URL", WAHA_URL).rstrip("/")
    WAHA_API_KEY = os.environ.get("WAHA_API_KEY", WAHA_API_KEY)
    OWNER_CHAT_ID = os.environ.get("OWNER_CHAT_ID", OWNER_CHAT_ID)
    print(f"[WaTunnel] Exit node listening on :{PORT} (WAHA={WAHA_URL})", flush=True)
    app.run(host="0.0.0.0", port=PORT, threaded=True)
