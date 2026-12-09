import SwiftUI
import CoreImage.CIFilterBuiltins

struct MainTabView: View {
    var body: some View {
        TabView {
            TunnelControlView()
                .tabItem {
                    Label("Tunnel", systemImage: "network")
                }

            BrowserTabView()
                .tabItem {
                    Label("Browser", systemImage: "globe")
                }
        }
        .tint(.white)
    }
}

struct TunnelControlView: View {
    @EnvironmentObject var engine: WaTunnelEngine
    @State private var phoneInput: String = "5218135537757"
    @State private var copied: Bool = false

    private let ciContext = CIContext()
    private let qrFilter = CIFilter.qrCodeGenerator()

    private func makeQRImage(_ str: String) -> UIImage? {
        qrFilter.message = Data(str.utf8)
        guard let output = qrFilter.outputImage else { return nil }
        let scaled = output.transformed(by: CGAffineTransform(scaleX: 8, y: 8))
        guard let cgImg = ciContext.createCGImage(scaled, from: scaled.extent) else { return nil }
        return UIImage(cgImage: cgImg)
    }

    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(alignment: .leading, spacing: 14) {
                    // Status header
                    HStack {
                        Circle()
                            .fill(engine.isConnected ? Color.green : Color.orange)
                            .frame(width: 10, height: 10)
                        Text(engine.isConnected ? "CONNECTED: \(engine.jid)" : (engine.isStarted ? "WAITING FOR LINK..." : "STOPPED"))
                            .font(.system(size: 13, weight: .bold, design: .monospaced))
                            .foregroundColor(.white)
                        Spacer()
                    }
                    .padding(12)
                    .background(Color(white: 0.1))
                    .cornerRadius(8)

                    // Action buttons
                    HStack(spacing: 10) {
                        Button(action: { engine.start() }) {
                            Text(engine.isStarted ? "ENGINE ON" : "START ENGINE")
                                .font(.system(size: 13, weight: .bold, design: .monospaced))
                                .frame(maxWidth: .infinity)
                                .padding(.vertical, 12)
                                .background(engine.isStarted ? Color(white: 0.25) : Color.white)
                                .foregroundColor(engine.isStarted ? .white : .black)
                                .cornerRadius(8)
                        }
                        .disabled(engine.isStarted)

                        Button(action: { engine.testHTTP() }) {
                            Text("TEST HTTP")
                                .font(.system(size: 13, weight: .bold, design: .monospaced))
                                .frame(maxWidth: .infinity)
                                .padding(.vertical, 12)
                                .background(Color(white: 0.16))
                                .foregroundColor(.white)
                                .cornerRadius(8)
                        }
                    }

                    // 8-Digit Phone Pairing (same-iPhone friendly!)
                    if !engine.isConnected {
                        VStack(alignment: .leading, spacing: 10) {
                            Text("PAIR ON THIS IPHONE (8-DIGIT CODE)")
                                .font(.system(size: 11, weight: .bold, design: .monospaced))
                                .foregroundColor(.gray)

                            HStack(spacing: 8) {
                                TextField("5218135537757", text: $phoneInput)
                                    .font(.system(size: 14, design: .monospaced))
                                    .padding(10)
                                    .background(Color(white: 0.14))
                                    .cornerRadius(6)
                                    .keyboardType(.numberPad)

                                Button(action: { engine.pairWithPhone(phoneInput) }) {
                                    Text("GET CODE")
                                        .font(.system(size: 12, weight: .bold, design: .monospaced))
                                        .padding(.horizontal, 14)
                                        .padding(.vertical, 11)
                                        .background(Color.white)
                                        .foregroundColor(.black)
                                        .cornerRadius(6)
                                }
                            }

                            if !engine.pairingCode.isEmpty {
                                HStack {
                                    Text(engine.pairingCode)
                                        .font(.system(size: 26, weight: .heavy, design: .monospaced))
                                        .foregroundColor(.green)
                                    Spacer()
                                    Button(action: {
                                        UIPasteboard.general.string = engine.pairingCode
                                        copied = true
                                    }) {
                                        Text(copied ? "COPIED" : "COPY")
                                            .font(.system(size: 12, weight: .bold, design: .monospaced))
                                            .padding(.horizontal, 12)
                                            .padding(.vertical, 8)
                                            .background(Color.green)
                                            .foregroundColor(.black)
                                            .cornerRadius(6)
                                    }
                                }
                                .padding(10)
                                .background(Color.black)
                                .cornerRadius(6)

                                Text("Paste into WhatsApp -> Linked Devices -> Link with phone number instead.")
                                    .font(.system(size: 11, design: .monospaced))
                                    .foregroundColor(.gray)
                            }
                        }
                        .padding(12)
                        .background(Color(white: 0.08))
                        .cornerRadius(8)
                    }

                    // QR Fallback
                    if !engine.qrCode.isEmpty && !engine.isConnected, let img = makeQRImage(engine.qrCode) {
                        VStack(spacing: 6) {
                            Text("OR SCAN QR FROM ANOTHER DEVICE")
                                .font(.system(size: 11, design: .monospaced))
                                .foregroundColor(.gray)
                            Image(uiImage: img)
                                .interpolation(.none)
                                .resizable()
                                .scaledToFit()
                                .frame(width: 190, height: 190)
                                .padding(8)
                                .background(Color.white)
                                .cornerRadius(8)
                        }
                        .frame(maxWidth: .infinity)
                    }

                    // Reset Auth
                    Button(action: { engine.resetAuth() }) {
                        Text("RESET WHATSAPP AUTH")
                            .font(.system(size: 12, weight: .semibold, design: .monospaced))
                            .frame(maxWidth: .infinity)
                            .padding(.vertical, 9)
                            .background(Color(white: 0.12))
                            .foregroundColor(.red)
                            .cornerRadius(6)
                    }

                    // Live Logs
                    VStack(alignment: .leading, spacing: 4) {
                        Text("LOGS (PROXY 127.0.0.1:8080)")
                            .font(.system(size: 11, weight: .bold, design: .monospaced))
                            .foregroundColor(.gray)
                        ForEach(Array(engine.logs.enumerated()), id: \.offset) { _, line in
                            Text(line)
                                .font(.system(size: 11, design: .monospaced))
                                .foregroundColor(Color(white: 0.85))
                                .frame(maxWidth: .infinity, alignment: .leading)
                        }
                    }
                    .padding(10)
                    .background(Color(white: 0.06))
                    .cornerRadius(8)
                }
                .padding(14)
            }
            .background(Color.black)
            .navigationTitle("WaTunnel iOS")
            .navigationBarTitleDisplayMode(.inline)
        }
    }
}
