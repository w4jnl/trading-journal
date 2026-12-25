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
                Text("Last known \(Self.when(asOf, tz: client.tz)): the journal is out of reach")
            }
            .font(Brand.text(12, relativeTo: .caption))
            .foregroundStyle(Brand.warnText)
            .frame(maxWidth: .infinity, alignment: .leading)
            .accessibilityIdentifier("stale")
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

extension View {
    func reloadsWhenLive(_ stale: Bool, _ action: @escaping () async -> Void) -> some View {
        modifier(ReloadWhenLive(stale: stale, action: action))
    }
}

/// The empty, loading and failed states every list shares.
struct LoadState<Content: View>: View {
    let loading: Bool
    let error: String?
    let empty: Bool
    var emptyTitle = "Nothing here"
    var emptySymbol = "tray"
    @ViewBuilder var content: () -> Content

    var body: some View {
        if let error {
            ContentUnavailableView(error, systemImage: "exclamationmark.triangle")
        } else if loading && empty {
            ProgressView().frame(maxWidth: .infinity, minHeight: 120)
        } else if empty {
            ContentUnavailableView(emptyTitle, systemImage: emptySymbol)
        } else {
            content()
        }
    }
}
