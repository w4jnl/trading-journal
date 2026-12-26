// What a screen says about its connection to the journal, and the states every list shares: the
// line under the title, the banner over a stored answer, the reload when the journal is back.
import SwiftUI

/// What the stream and the last fetch say, in words.
struct ConnectionLine: View {
    @Environment(Client.self) private var client

    var body: some View {
        HStack(spacing: 6) {
            Circle().fill(client.connectionColor).frame(width: 7, height: 7)
            Text(client.connectionText).font(Brand.text(12, relativeTo: .caption)).foregroundStyle(Brand.fgMuted)
        }
        .accessibilityElement(children: .combine)
    }
}

extension Client {
    var connectionColor: Color {
        switch connection {
        case .live: Brand.pos
        case .connecting: Brand.fgSubtle
        case .down, .unauthorized: Brand.neg
        case .off: Brand.fgSubtle
        }
    }

    var connectionText: String {
        switch connection {
        case .live: return "live"
        case .connecting: return "connecting"
        case .off: return "not paired"
        case .unauthorized: return "key revoked: pair again"
        case .down(let since):
            if let asOf { return "no news since \(Formatting.clock(asOf, tz: tz))" }
            return "offline since \(Formatting.clock(since, tz: tz))"
        }
    }
}

/// The connection under a screen's title. iOS 26 gives the navigation bar a subtitle, the place
/// Messages and Mail put a line like this; a view in the bar would sit in a glass circle that
/// looks like a button and is too small for the words. Earlier systems keep the line as a plain
/// leading item, which they draw without a background.
struct ConnectionSubtitle: ViewModifier {
    @Environment(Client.self) private var client

    func body(content: Content) -> some View {
        if #available(iOS 26, *) {
            content.navigationSubtitle(client.connectionText)
        } else {
            content.toolbar { ToolbarItem(placement: .topBarLeading) { ConnectionLine() } }
        }
    }
}

extension View {
    func connectionSubtitle() -> some View { modifier(ConnectionSubtitle()) }
}

/// What a screen says over a stored answer: when the journal last gave it. Nothing when the
/// answer is live. A screen puts it first, over the content it qualifies.
struct StaleBanner: View {
    let asOf: Date?
    @Environment(Client.self) private var client

    init(_ asOf: Date?) { self.asOf = asOf }

    var body: some View {
        if let asOf {
            HStack(spacing: 6) {
                Image(systemName: "clock.arrow.circlepath")
                Text(Self.text(Self.when(asOf, tz: client.tz), client.connection))
            }
            .font(Brand.text(12, relativeTo: .caption))
            .foregroundStyle(Self.isTrouble(client.connection) ? Brand.warnText : Brand.fgMuted)
            .frame(maxWidth: .infinity, alignment: .leading)
            .accessibilityIdentifier("stale")
        }
    }

    /// What the banner says: a stored answer shown for the second a connect takes is no sign of
    /// trouble, and one that is about to be replaced says only its time.
    nonisolated static func text(_ when: String, _ c: Client.Connection) -> String {
        switch c {
        case .connecting: "Last known \(when), connecting"
        case .down: "Last known \(when): the journal is out of reach"
        case .unauthorized: "Last known \(when): the journal no longer accepts this phone's key"
        case .live, .off: "Last known \(when)"
        }
    }

    nonisolated static func isTrouble(_ c: Client.Connection) -> Bool {
        switch c {
        case .down, .unauthorized: true
        case .connecting, .live, .off: false
        }
    }

    /// The clock alone on the same day, the day with it otherwise.
    nonisolated static func when(_ d: Date, tz: TimeZone, now: Date = .now) -> String {
        let clock = Formatting.clock(d, tz: tz)
        let day = Formatting.day(d, tz: tz)
        return day == Formatting.day(now, tz: tz) ? clock : "\(Formatting.dayLabel(day, tz: tz)) \(clock)"
    }
}

/// Loads again when the journal comes back within reach, so a screen on a stored answer gets
/// the live one (the version event does that only when something changed meanwhile). It follows
/// the stream's openings, which a read's failure also provokes, so a flap the socket missed
/// still ends in a reload.
struct ReloadWhenLive: ViewModifier {
    let stale: Bool
    let action: () async -> Void
    @Environment(Client.self) private var client

    func body(content: Content) -> some View {
        content.onChange(of: client.reconnects) { _, _ in
            if client.connection.isLive, stale { Task { await action() } }
        }
    }
}

/// Loads again when the journal's data changed. A screen that is not showing (another tab, one
/// under a pushed screen) waits until it does; a change during a load leads to one more.
struct ReloadOnChange: ViewModifier {
    let action: () async -> Void
    @Environment(Client.self) private var client
    @State private var reloader = Reloader()

    func body(content: Content) -> some View {
        content
            .onChange(of: client.published) { _, _ in reloader.changed(action) }
            .onAppear { reloader.show(true, action) }
            .onDisappear { reloader.show(false, action) }
    }
}

extension View {
    func reloadsOnChange(_ action: @escaping () async -> Void) -> some View {
        modifier(ReloadOnChange(action: action))
    }

    func reloadsWhenLive(_ stale: Bool, _ action: @escaping () async -> Void) -> some View {
        modifier(ReloadWhenLive(stale: stale, action: action))
    }
}

/// What a screen shows while it has nothing: that it loads, why it could not, or that there is
/// nothing. A screen that holds an answer shows that instead, whatever a later load ran into.
struct LoadState: View {
    var error: String?
    var loading = true
    var empty = "Nothing here"
    var symbol = "tray"
    var detail: String?

    var body: some View {
        Group {
            if let error {
                ContentUnavailableView(error, systemImage: "exclamationmark.triangle")
            } else if loading {
                ProgressView().frame(maxWidth: .infinity, minHeight: 200)
            } else {
                ContentUnavailableView(empty, systemImage: symbol, description: detail.map { Text($0) })
            }
        }
        .listRowBackground(Color.clear)
        .listRowSeparator(.hidden)
    }

    /// The error a failed load leaves on a screen: none when it still shows an answer, or when
    /// the app gave up on the request itself.
    static func error(_ e: Error, showing: Bool) -> String? {
        showing || Client.isCancelled(e) ? nil : e.localizedDescription
    }
}
