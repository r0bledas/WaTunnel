import Foundation
import SwiftUI
import Watunnelcore

final class WaTunnelEngine: NSObject, ObservableObject, WatunnelcoreCallbackProtocol {
    @Published var isConnected: Bool = false
    @Published var isStarted: Bool = false
    @Published var jid: String = ""
    @Published var qrCode: String = ""
    @Published var pairingCode: String = ""
    @Published var logs: [String] = ["WaTunnel iOS v0.4.0 ready (LiveContainer compatible)."]

    private var dataDir: String {
        let urls = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)
        let dir = urls[0].appendingPathComponent("watunnel", isDirectory: true)
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir.path
    }

    func appendLog(_ line: String) {
        DispatchQueue.main.async {
            self.logs.append(line)
            if self.logs.count > 120 {
                self.logs.removeFirst(self.logs.count - 120)
            }
        }
    }

    func start() {
        guard !isStarted else { return }
        isStarted = true
        appendLog("Starting embedded WhatsApp + HTTP/HTTPS proxy (127.0.0.1:8080)...")
        DispatchQueue.global(qos: .userInitiated).async {
            var err: NSError?
            let ok = WatunnelcoreStart(self.dataDir, self, &err)
            if !ok || err != nil {
                self.appendLog("Start error: \(err?.localizedDescription ?? "unknown")")
                DispatchQueue.main.async { self.isStarted = false }
            }
        }
    }

    func pairWithPhone(_ phone: String) {
        let clean = phone.filter { $0.isNumber }
        guard clean.count >= 10 else {
            appendLog("Enter full phone with country code (e.g. 5218135537757)")
            return
        }
        if !isStarted {
            start()
        }
        appendLog("Requesting 8-digit pairing code for +\(clean)...")
        DispatchQueue.global(qos: .userInitiated).async {
            Thread.sleep(forTimeInterval: 1.5)
            var err: NSError?
            let code = WatunnelcorePairPhone(clean, &err)
            DispatchQueue.main.async {
                if let err = err {
                    self.appendLog("PairPhone error: \(err.localizedDescription)")
                } else {
                    self.pairingCode = code
                    self.appendLog("PAIR CODE: \(code)")
                }
            }
        }
    }

    func testHTTP() {
        appendLog("Testing GET http://example.com over WhatsApp...")
        DispatchQueue.global(qos: .userInitiated).async {
            let res = WatunnelcoreTestFetch("http://example.com")
            self.appendLog("TEST RESULT: \(res)")
        }
    }

    func resetAuth() {
        WatunnelcoreResetAuth(dataDir)
        DispatchQueue.main.async {
            self.isConnected = false
            self.isStarted = false
            self.jid = ""
            self.qrCode = ""
            self.pairingCode = ""
        }
        appendLog("Auth reset. Tap Start Engine to link again.")
    }

    // MARK: - WatunnelcoreCallbackProtocol
    func onQR(_ code: String?) {
        guard let code = code, !code.isEmpty else { return }
        DispatchQueue.main.async {
            self.qrCode = code
        }
    }

    func onStatus(_ connected: Bool, jid: String?) {
        DispatchQueue.main.async {
            self.isConnected = connected
            self.jid = jid ?? ""
            if connected {
                self.qrCode = ""
                self.pairingCode = ""
            }
        }
    }

    func onLog(_ line: String?) {
        if let line = line {
            appendLog(line)
        }
    }
}
