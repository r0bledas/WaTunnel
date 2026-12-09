import SwiftUI
import WebKit
import Network

final class ProxyWebViewStore: ObservableObject {
    let webView: WKWebView
    @Published var currentURL: String = "https://www.google.com"
    @Published var isLoading: Bool = false

    init() {
        let config = WKWebViewConfiguration()
        let dataStore = WKWebsiteDataStore.default()
        let endpoint = NWEndpoint.hostPort(host: .ipv4(.loopback), port: NWEndpoint.Port(integerLiteral: 8080))
        let proxyConfig = ProxyConfiguration(httpCONNECTProxy: endpoint)
        dataStore.proxyConfigurations = [proxyConfig]
        config.websiteDataStore = dataStore
        config.allowsInlineMediaPlayback = true

        self.webView = WKWebView(frame: .zero, configuration: config)
        self.webView.customUserAgent = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_5 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.5 Mobile/15E148 Safari/604.1"
    }

    func load(_ input: String) {
        let trimmed = input.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        let urlString: String
        if trimmed.hasPrefix("http://") || trimmed.hasPrefix("https://") {
            urlString = trimmed
        } else if trimmed.contains(".") && !trimmed.contains(" ") {
            urlString = "https://" + trimmed
        } else {
            let encoded = trimmed.addingPercentEncoding(withAllowedCharacters: .urlQueryAllowed) ?? trimmed
            urlString = "https://www.google.com/search?q=\(encoded)"
        }
        if let url = URL(string: urlString) {
            currentURL = urlString
            webView.load(URLRequest(url: url))
        }
    }
}

struct ProxyWebViewRepresentable: UIViewRepresentable {
    let webView: WKWebView

    func makeUIView(context: Context) -> WKWebView {
        webView
    }

    func updateUIView(_ uiView: WKWebView, context: Context) {}
}

struct BrowserTabView: View {
    @EnvironmentObject var engine: WaTunnelEngine
    @StateObject private var store = ProxyWebViewStore()
    @State private var addressText: String = "https://www.google.com"

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 8) {
                Button(action: { store.webView.goBack() }) {
                    Image(systemName: "chevron.left")
                        .font(.system(size: 16, weight: .semibold))
                }
                .foregroundColor(.white)

                Button(action: { store.webView.goForward() }) {
                    Image(systemName: "chevron.right")
                        .font(.system(size: 16, weight: .semibold))
                }
                .foregroundColor(.white)

                TextField("Search Google or enter URL", text: $addressText)
                    .textFieldStyle(.plain)
                    .font(.system(size: 14, design: .monospaced))
                    .padding(.horizontal, 10)
                    .padding(.vertical, 7)
                    .background(Color(white: 0.12))
                    .cornerRadius(6)
                    .autocapitalization(.none)
                    .disableAutocorrection(true)
                    .keyboardType(.URL)
                    .submitLabel(.go)
                    .onSubmit {
                        store.load(addressText)
                    }

                Button(action: { store.load(addressText) }) {
                    Text("GO")
                        .font(.system(size: 12, weight: .bold, design: .monospaced))
                        .padding(.horizontal, 10)
                        .padding(.vertical, 7)
                        .background(Color.white)
                        .foregroundColor(.black)
                        .cornerRadius(6)
                }

                Button(action: { store.webView.reload() }) {
                    Image(systemName: "arrow.clockwise")
                        .font(.system(size: 15, weight: .semibold))
                }
                .foregroundColor(.white)
            }
            .padding(.horizontal, 10)
            .padding(.vertical, 8)
            .background(Color.black)

            if !engine.isConnected {
                Text("Tunnel not connected yet — start & link in the Tunnel tab first.")
                    .font(.system(size: 12, design: .monospaced))
                    .foregroundColor(.yellow)
                    .padding(6)
                    .frame(maxWidth: .infinity)
                    .background(Color(white: 0.1))
            }

            ProxyWebViewRepresentable(webView: store.webView)
                .ignoresSafeArea(edges: .bottom)
        }
        .background(Color.black)
    }
}
