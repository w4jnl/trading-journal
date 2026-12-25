// The shell: five tabs on an iPhone (in landscape too: its regular width is not room for a
// sidebar), a sidebar on an iPad with the width for it, each section its own NavigationStack
// with a typed path. Every way
// in (a tap on a notification, a tj:// link, the -open launch argument) sets client.pendingRoute
// and lands here.
import SwiftUI

struct RootView: View {
    @Environment(Client.self) private var client
    @Environment(Settings.self) private var settings
    @Environment(LockGate.self) private var lock
    @Environment(\.horizontalSizeClass) private var sizeClass
    @State private var tab: Route.Tab = .today
    @State private var paths: [Route.Tab: [Route]] = [:]
    @State private var pairing: Route?
    /// The iPad's third column: what the trades and the journal list selected, each its own.
    @State private var selected: [Route.Tab: Route] = [:]
    /// What the detail column pushed on top of the selection; a new selection starts clean.
    @State private var detailPaths: [Route.Tab: [Route]] = [:]

    /// An iPad with the width for columns; a phone keeps its tabs in landscape too.
    private var wide: Bool { sizeClass == .regular && UIDevice.current.userInterfaceIdiom == .pad }

    var body: some View {
        Group {
            if wide, tab == .trades || tab == .journal {
                // three columns: the sections, the list, the thing
                NavigationSplitView {
                    sidebar
                } content: {
                    NavigationStack(path: binding(tab)) {
                        Group {
                            if tab == .trades { TradesView(selection: selection(.trades)) } else { JournalView(selection: selection(.journal)) }
                        }
                        .navigationDestination(for: Route.self) { destination($0) }
                    }
                } detail: {
                    NavigationStack(path: Binding(get: { detailPaths[tab] ?? [] }, set: { detailPaths[tab] = Self.deduplicated($0, was: detailPaths[tab] ?? []) })) {
                        if let route = selected[tab] {
                            destination(route).id(route).navigationDestination(for: Route.self) { destination($0) }
                        } else {
                            ContentUnavailableView(tab == .trades ? "Pick a trade" : "Pick a note", systemImage: tab.symbol)
                        }
                    }
                }
            } else if wide {
                NavigationSplitView {
                    sidebar
                } detail: {
                    stack(tab)
                }
            } else {
                TabView(selection: $tab) {
                    ForEach(Route.Tab.allCases, id: \.self) { t in
                        stack(t)
                            .tabItem { Label(t.title, systemImage: t.symbol) }
                            .tag(t)
                    }
                }
            }
        }
        .tint(Brand.accent)
        .sensoryFeedback(.impact(weight: .light), trigger: client.confirmations)
        .fullScreenCover(item: $pairing) { route in
            PairView(prefill: route)
        }
        .onAppear {
            client.start()
            Task { await Notifications.shared.refreshAuthorization() }
            if !settings.isPaired { pairing = .pair(server: settings.serverURL.isEmpty ? nil : settings.serverURL, code: nil) }
            // development: `simctl launch … -open trade/5` opens a screen straight away
            if let o = UserDefaults.standard.string(forKey: "open"), let r = Route.from(route: o) {
                client.pendingRoute = r
            }
        }
        .onOpenURL { url in
            if lock.admits(url) { follow(url) }
        }
        .onChange(of: lock.isOpen) { _, open in
            if open, let url = lock.takePending() { follow(url) }
        }
        .onChange(of: client.pendingRoute) { _, r in
            guard let r else { return }
            client.pendingRoute = nil
            open(r)
        }
        .onChange(of: client.connection) { _, c in
            if c == .unauthorized, pairing == nil { pairing = .pair(server: settings.serverURL, code: nil) }
        }
        .onChange(of: settings.apiKey) { _, _ in
            Task { await Notifications.shared.registerIfNeeded() } // paired again: the token goes to this server
        }
    }

    private var sidebar: some View {
        List(Route.Tab.allCases, id: \.self, selection: Binding(get: { Optional(tab) }, set: { if let t = $0 { tab = t } })) { t in
            Label(t.title, systemImage: t.symbol)
        }
        .navigationTitle("Trade Log")
        .toolbar {
            Button { Task { await client.refreshToday(refresh: true) } } label: { Label("Refresh", systemImage: "arrow.clockwise") }
                .keyboardShortcut("r", modifiers: .command)
        }
    }

    private func stack(_ t: Route.Tab) -> some View {
        NavigationStack(path: binding(t)) {
            root(t).navigationDestination(for: Route.self) { destination($0) }
        }
    }

    /// The tab's path. A link to a screen already on the stack returns to it instead of
    /// stacking a copy: a day's nudge that names the day, a note's trade that opened the note.
    private func binding(_ t: Route.Tab) -> Binding<[Route]> {
        Binding(get: { paths[t] ?? [] }, set: { paths[t] = Self.deduplicated($0, was: paths[t] ?? []) })
    }

    nonisolated static func deduplicated(_ new: [Route], was old: [Route]) -> [Route] {
        guard new.count == old.count + 1, let last = new.last, let i = old.firstIndex(of: last) else { return new }
        return Array(old[...i])
    }

    /// What a list on the iPad selected; another one starts the detail column clean.
    private func selection(_ t: Route.Tab) -> Binding<Route?> {
        Binding(get: { selected[t] }, set: { select($0, in: t) })
    }

    private func select(_ r: Route?, in t: Route.Tab) {
        if selected[t] != r { detailPaths[t] = [] }
        selected[t] = r
    }

    private func follow(_ url: URL) {
        if let r = Route.parse(url) { client.pendingRoute = r }
    }

    private func open(_ r: Route) {
        if case .pair = r {
            pairing = r
            return
        }
        pairing = nil
        tab = r.tab
        switch r {
        case .today, .settings: paths[r.tab] = []
        case .trade where wide, .journal where wide:
            paths[r.tab] = []
            select(r, in: r.tab)
        default: paths[r.tab] = [r]
        }
    }

    @ViewBuilder
    private func root(_ t: Route.Tab) -> some View {
        switch t {
        case .today: TodayView()
        case .trades: TradesView()
        case .journal: JournalView()
        case .calendar: CalendarView()
        case .settings: SettingsView(pair: { pairing = .pair(server: settings.serverURL, code: nil) })
        }
    }

    @ViewBuilder
    private func destination(_ r: Route) -> some View {
        switch r {
        case .today: TodayView()
        case .day(let d): DayView(day: d)
        case .trade(let id): TradeDetailView(id: id)
        case .position(let acc, let sym): PositionDetailView(accountId: acc, symbol: sym)
        case .journal(let id): JournalEntryView(id: id)
        case .library: LibraryView()
        case .strategy(let id): StrategyView(id: id)
        case .nudges: NudgesView()
        case .plan: PlanView()
        case .accounts: AccountsView()
        case .account(let id): AccountDetailView(accountId: id)
        case .accountTrades(let id): TradesView(initial: .init(accountId: id))
        case .settings: SettingsView(pair: { pairing = .pair(server: settings.serverURL, code: nil) })
        case .notificationSettings: NotificationSettingsView()
        case .licences: LicencesView()
        case .digest(let w): DigestView(week: w)
        case .pair: EmptyView()
        }
    }
}

extension Route: Identifiable {
    var id: String { url.absoluteString }
}
