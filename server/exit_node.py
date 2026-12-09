"""WaTunnel Exit Node (Home Fiber / T450) - Zero External Dependencies (Python stdlib).

Receives batched, gzipped HTTP/DNS and full-duplex TCP/HTTPS CONNECT stream packets
over WhatsApp (!WTUN_REQ:) via WAHA, executes them on the home network, compresses
responses, and sends them back over WhatsApp (!WTUN_RES: or .gz document via /api/sendFile).
"""
import base64
import gzip
import json
import os
import select
import socket
import threading
import time
import urllib.error
import urllib.request
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

WAHA_URL = os.environ.get("WAHA_URL", "http://localhost:3001").rstrip("/")
WAHA_API_KEY = os.environ.get("WAHA_API_KEY", "")
WAHA_SESSION = os.environ.get("WAHA_SESSION", "default")
OWNER_CHAT_ID = os.environ.get("OWNER_CHAT_ID", "")
PORT = int(os.environ.get("WATUNNEL_PORT", "5065"))
MAX_INLINE_BYTES = 18000

_SEEN_KEYS = set()
_SEEN_LOCK = threading.Lock()
_WAHA_SEND_LOCK = threading.Lock()
_TCP_STREAMS = {}
_TCP_LOCK = threading.Lock()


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
    with _WAHA_SEND_LOCK:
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
    with _WAHA_SEND_LOCK:
        with urllib.request.urlopen(req, timeout=30) as r:
            return r.status


def send_tunnel_packet(chat_id, req_id, obj):
    gz_bytes = gzip.compress(json.dumps(obj).encode("utf-8"), compresslevel=6)
    if len(gz_bytes) <= MAX_INLINE_BYTES:
        pkt = "!WTUN_RES:" + json.dumps({
            "id": req_id,
            "gz_b64": base64.b64encode(gz_bytes).decode("ascii"),
        })
        send_text(chat_id, pkt)
    else:
        send_gz_file(chat_id, req_id, gz_bytes)
    return len(gz_bytes)


class TcpStream:
    def __init__(self, sid, chat_id, sock):
        self.sid = sid
        self.chat_id = chat_id
        self.sock = sock
        self.closed = False
        self.tx_seq = 0
        self.rx_next = 0
        self.rx_buf = {}
        self.lock = threading.Lock()
        self.last_active = time.time()

    def write_ordered(self, seq, data):
        with self.lock:
            if self.closed:
                return
            self.last_active = time.time()
            self.rx_buf[seq] = data
            while self.rx_next in self.rx_buf:
                chunk = self.rx_buf.pop(self.rx_next)
                self.rx_next += 1
                if chunk:
                    try:
                        self.sock.sendall(chunk)
                    except Exception:
                        self.close_local()
                        return

    def close_local(self):
        with self.lock:
            if self.closed:
                return
            self.closed = True
        try:
            self.sock.shutdown(socket.SHUT_RDWR)
        except Exception:
            pass
        try:
            self.sock.close()
        except Exception:
            pass
        with _TCP_LOCK:
            _TCP_STREAMS.pop(self.sid, None)

    def reader_loop(self):
        try:
            self.sock.setblocking(False)
            buf = bytearray()
            last_flush = time.time()
            while not self.closed:
                if time.time() - self.last_active > 90:
                    break
                rlist, _, _ = select.select([self.sock], [], [], 0.08)
                if rlist:
                    try:
                        chunk = self.sock.recv(32768)
                    except BlockingIOError:
                        chunk = None
                    except Exception:
                        break
                    if chunk == b"":
                        break
                    if chunk:
                        buf.extend(chunk)
                        self.last_active = time.time()
                now = time.time()
                flush_window = 0.08 if self.tx_seq == 0 else 0.18
                if buf and (len(buf) >= 40960 or (now - last_flush) >= flush_window):
                    self._flush_buf(buf)
                    buf.clear()
                    last_flush = now
            if buf:
                self._flush_buf(buf)
                buf.clear()
        finally:
            seq = self.tx_seq
            self.tx_seq += 1
            self.close_local()
            try:
                send_tunnel_packet(self.chat_id, self.sid, {
                    "id": self.sid,
                    "kind": "tcp_close",
                    "seq": seq,
                })
            except Exception as exc:
                print(f"[WaTunnel] tcp_close send err {self.sid}: {exc}", flush=True)

    def _flush_buf(self, buf):
        seq = self.tx_seq
        self.tx_seq += 1
        try:
            send_tunnel_packet(self.chat_id, self.sid, {
                "id": self.sid,
                "kind": "tcp_data",
                "seq": seq,
                "b64": base64.b64encode(bytes(buf)).decode("ascii"),
            })
        except Exception as exc:
            print(f"[WaTunnel] tcp_data send err {self.sid}: {exc}", flush=True)
            self.close_local()


NOISY_DOMAINS = (
    "datadoghq.com",
    "crashlytics.com",
    "app-measurement.com",
    "firebaselogging-pa.googleapis.com",
)


def handle_tcp_open(chat_id, spec):
    sid = spec.get("id", "")
    host = spec.get("host", "")
    port = int(spec.get("port", 443))
    zero_rtt = bool(spec.get("zero_rtt", False))
    init_b64 = spec.get("b64") or ""

    if any(host.endswith(d) for d in NOISY_DOMAINS):
        print(f"[WaTunnel] DROP noisy host {host}:{port}", flush=True)
        send_tunnel_packet(chat_id, sid, {"id": sid, "kind": "tcp_close", "seq": 0})
        return

    try:
        sock = socket.create_connection((host, port), timeout=12)
        if init_b64:
            sock.sendall(base64.b64decode(init_b64))
        st = TcpStream(sid, chat_id, sock)
        with _TCP_LOCK:
            old = _TCP_STREAMS.get(sid)
            if old:
                old.close_local()
            # Keep max 8 concurrent streams to avoid WAHA send backlog
            while len(_TCP_STREAMS) >= 8:
                oldest_id = min(_TCP_STREAMS, key=lambda k: _TCP_STREAMS[k].last_active)
                _TCP_STREAMS[oldest_id].close_local()
            _TCP_STREAMS[sid] = st
        if not zero_rtt:
            send_tunnel_packet(chat_id, sid, {"id": sid, "kind": "tcp_open", "ok": True})
        threading.Thread(target=st.reader_loop, daemon=True).start()
        print(f"[WaTunnel] TCP OPEN{'(0RTT)' if zero_rtt else ''} {sid} -> {host}:{port} (init={len(init_b64)}b64)", flush=True)
    except Exception as exc:
        print(f"[WaTunnel] TCP OPEN FAIL {sid} -> {host}:{port}: {exc}", flush=True)
        if zero_rtt:
            send_tunnel_packet(chat_id, sid, {"id": sid, "kind": "tcp_close", "seq": 0})
        else:
            send_tunnel_packet(chat_id, sid, {
                "id": sid,
                "kind": "tcp_open",
                "ok": False,
                "error": str(exc),
            })


def handle_tcp_data(spec):
    sid = spec.get("id", "")
    seq = int(spec.get("seq", 0))
    raw = base64.b64decode(spec.get("b64") or "")
    # Brief wait in case tcp_data arrives milliseconds before tcp_open finishes
    st = None
    for _ in range(30):
        with _TCP_LOCK:
            st = _TCP_STREAMS.get(sid)
        if st is not None:
            break
        time.sleep(0.1)
    if st is not None:
        st.write_ordered(seq, raw)


def handle_tcp_close(spec):
    sid = spec.get("id", "")
    with _TCP_LOCK:
        st = _TCP_STREAMS.get(sid)
    if st is not None:
        st.close_local()


def handle_http_req(spec):
    url = spec.get("url", "")
    method = (spec.get("method") or "GET").upper()
    raw_headers = spec.get("headers") or {"User-Agent": "WaTunnel/0.3"}
    # Strip hop-by-hop & Accept-Encoding so upstream returns plain HTML (our WAHA tunnel already gzips!)
    headers = {
        k: v for k, v in raw_headers.items()
        if k.lower() not in ("accept-encoding", "proxy-connection", "connection", "host")
    }
    headers["Accept-Encoding"] = "identity"
    body_b64 = spec.get("body_b64")
    body = base64.b64decode(body_b64) if body_b64 else None
    req = urllib.request.Request(url, data=body, headers=headers, method=method)
    try:
        with urllib.request.urlopen(req, timeout=20) as resp:
            raw = resp.read(2 * 1024 * 1024)
            resp_hdrs = dict(resp.headers.items())
            if (resp.headers.get("Content-Encoding") or "").lower() == "gzip":
                try:
                    raw = gzip.decompress(raw)
                except Exception:
                    pass
                resp_hdrs = {k: v for k, v in resp_hdrs.items() if k.lower() != "content-encoding"}
            return {
                "status": resp.status,
                "headers": resp_hdrs,
                "body_b64": base64.b64encode(raw).decode("ascii"),
            }
    except urllib.error.HTTPError as e:
        raw = e.read(512 * 1024)
        resp_hdrs = dict(e.headers.items()) if e.headers else {}
        if e.headers and (e.headers.get("Content-Encoding") or "").lower() == "gzip":
            try:
                raw = gzip.decompress(raw)
            except Exception:
                pass
            resp_hdrs = {k: v for k, v in resp_hdrs.items() if k.lower() != "content-encoding"}
        return {
            "status": e.code,
            "headers": resp_hdrs,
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


class ExitNodeHandler(BaseHTTPRequestHandler):
    def log_message(self, fmt, *args):
        print("[WaTunnel]", fmt % args, flush=True)

    def _reply(self, code, obj):
        raw = json.dumps(obj).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def do_GET(self):
        with _TCP_LOCK:
            active_tcp = len(_TCP_STREAMS)
        self._reply(200, {
            "status": "running",
            "service": "WaTunnel-ExitNode",
            "version": "0.5.0",
            "port": PORT,
            "active_tcp_streams": active_tcp,
        })

    def do_POST(self):
        length = int(self.headers.get("Content-Length") or 0)
        raw_body = self.rfile.read(length) if length > 0 else b"{}"
        try:
            data = json.loads(raw_body.decode("utf-8", errors="replace"))
        except Exception:
            return self._reply(400, {"ok": False, "error": "invalid json"})

        payload = data.get("payload") or {}
        chat_id = payload.get("from") or ""
        body = (payload.get("body") or "").strip()

        if not body.startswith("!WTUN_REQ:") or not chat_id:
            return self._reply(200, {"ok": True})
        if OWNER_CHAT_ID and chat_id != OWNER_CHAT_ID:
            return self._reply(200, {"ok": True, "ignored": "unauthorized"})

        try:
            spec = json.loads(body[len("!WTUN_REQ:"):].strip())
        except Exception as exc:
            return self._reply(400, {"ok": False, "error": str(exc)})

        req_id = spec.get("id") or ""
        kind = spec.get("kind", "http")
        seq = spec.get("seq", "")
        dedup_key = f"{req_id}:{kind}:{seq}"
        if not req_id:
            return self._reply(200, {"ok": True})
        with _SEEN_LOCK:
            if dedup_key in _SEEN_KEYS:
                return self._reply(200, {"ok": True, "dedup": True})
            _SEEN_KEYS.add(dedup_key)
            if len(_SEEN_KEYS) > 2000:
                _SEEN_KEYS.clear()

        if kind == "tcp_open":
            threading.Thread(target=handle_tcp_open, args=(chat_id, spec), daemon=True).start()
            return self._reply(200, {"ok": True, "id": req_id, "kind": kind})
        if kind == "tcp_data":
            threading.Thread(target=handle_tcp_data, args=(spec,), daemon=True).start()
            return self._reply(200, {"ok": True, "id": req_id, "kind": kind})
        if kind == "tcp_close":
            threading.Thread(target=handle_tcp_close, args=(spec,), daemon=True).start()
            return self._reply(200, {"ok": True, "id": req_id, "kind": kind})

        result = handle_dns_req(spec) if kind == "dns" else handle_http_req(spec)
        res_obj = {"id": req_id, "kind": kind, **result}
        nbytes = send_tunnel_packet(chat_id, req_id, res_obj)
        self._reply(200, {"ok": True, "id": req_id, "bytes": nbytes})


if __name__ == "__main__":
    _load_dotenv()
    WAHA_URL = os.environ.get("WAHA_URL", WAHA_URL).rstrip("/")
    WAHA_API_KEY = os.environ.get("WAHA_API_KEY", WAHA_API_KEY)
    OWNER_CHAT_ID = os.environ.get("OWNER_CHAT_ID", OWNER_CHAT_ID)
    srv = ThreadingHTTPServer(("0.0.0.0", PORT), ExitNodeHandler)
    print(f"[WaTunnel] Exit node v0.3.0 listening on :{PORT} (WAHA={WAHA_URL})", flush=True)
    srv.serve_forever()
