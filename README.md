# WaTunnel

An Android-focused, zero-rated **VPN & HTTP/DNS tunnel over WhatsApp** built on the WaHarness protocol architecture.

Instead of forwarding raw IP packets 1-to-1 (which stall over WhatsApp's 0.5s-1.5s latency), WaTunnel terminates TCP locally on Android (`VpnService` + `tun2socks` -> local Termux/Baileys proxy), batches & gzips requests into `!WTUN_REQ:` frames over your WhatsApp self-chat, and exits through your home fiber exit node (`server/exit_node.py`).

## Why It Works in Zero-Rated Environments
- Uses a real WhatsApp Web/Baileys session (`*.whatsapp.net`) sending standard WhatsApp text messages and `.gz` document attachments—no spoofed SNI headers.
- `WaTunnelVpnService.kt` excludes `com.whatsapp`, `com.whatsapp.w4b`, and `com.termux` via `addDisallowedApplication()` so tunnel transport traffic stays on the carrier's zero-rated WhatsApp path without creating a VPN loop.

## Components
1. `server/exit_node.py` — Lightweight Python/Flask home exit node (connects to WAHA, executes HTTP/DNS requests, returns gzipped `!WTUN_RES:` or `!WTUN_FILE:` documents).
2. `client-termux/proxy.js` — Node.js + Baileys local HTTP proxy on `127.0.0.1:8080` (works immediately in Termux with any proxy-aware browser/CLI).
3. `android/` — No-root Android `VpnService` scaffold (`WaTunnelVpnService.kt`) with loop exclusion ready to wire into `tun2socks`.

## Honest Limitations
- Designed for lightweight browsing, APIs, SSH, and messaging—**not** video streaming or heavy real-time apps due to WhatsApp round-trip latency and message rate limits.

## Ecosystem & You May Also Be Interested In
- **[AGY-Portable](https://github.com/r0bledas/AGY-Portable)** — Portable multi-OS AGY CLI runtime & multi-account vault manager.
- **[WAHA-AGY-Bridge](https://github.com/r0bledas/WAHA-AGY-Bridge)** — 24/7 WhatsApp AI bridge with warm worker pool, live 2-bucket quota rotation, Tunnel SSH, and zero-rate Web Engine.
- **[WaHarness](https://github.com/r0bledas/WaHarness)** — Native macOS SwiftUI app + OpenCode-style terminal TUI client over zero-rated WhatsApp.
- **[WAHA-SSH](https://github.com/r0bledas/WAHA-SSH)** — Standalone zero-AI Tunnel SSH over WhatsApp.
- **[WaTunnel](https://github.com/r0bledas/WaTunnel)** *(this repo)* — Android zero-rated VPN & HTTP/DNS tunnel over WhatsApp.
