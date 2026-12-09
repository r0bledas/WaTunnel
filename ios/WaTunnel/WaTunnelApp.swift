import SwiftUI

@main
struct WaTunnelApp: App {
    @StateObject private var engine = WaTunnelEngine()

    var body: some Scene {
        WindowGroup {
            MainTabView()
                .environmentObject(engine)
                .preferredColorScheme(.dark)
        }
    }
}
