// How a change on the server becomes a refetch on the phone without one request per fill: a run
// of version events is announced once, a screen fetches one at a time and remembers a change that
// came meanwhile, and the warm-up fetches only what moved. The decisions are pure, for the tests.
import Foundation

/// When a run of version events is announced to the screens: half a second after the last one,
/// and never later than two seconds after the first, so a steady stream of fills still shows.
enum Burst {
    static let quiet: Duration = .milliseconds(500)
    static let longest: Duration = .seconds(2)

    /// How long to wait after an event that came `elapsed` after the run's first.
    nonisolated static func wait(elapsed: Duration) -> Duration {
        min(quiet, max(.zero, longest - elapsed))
    }
}

/// One fetch at a time for a run of changes. A change that arrives while a fetch runs, or while
/// nobody looks at the screen, is remembered and leads to exactly one more.
struct Coalescer: Equatable, Sendable {
    private(set) var pending = false
    private(set) var running = false
    /// The screen is not showing: changes wait until it does.
    var paused = false

    mutating func change() { pending = true }

    /// Whether a fetch starts now; it takes every change so far with it.
    mutating func begin() -> Bool {
        guard pending, !running, !paused else { return false }
        pending = false
        running = true
        return true
    }

    mutating func end() { running = false }
}

/// Runs a screen's reload as its Coalescer says.
@MainActor
final class Reloader {
    private var state = Coalescer()
    private(set) var task: Task<Void, Never>?

    func changed(_ work: @escaping () async -> Void) {
        state.change()
        run(work)
    }

    func show(_ on: Bool, _ work: @escaping () async -> Void) {
        state.paused = !on
        run(work)
    }

    private func run(_ work: @escaping () async -> Void) {
        guard state.begin() else { return }
        task = Task {
            repeat {
                await work()
                state.end()
            } while state.begin()
        }
    }
}

/// What the warm-up has kept: a full pass once a trading day (and again after some hours), and
/// between those only the trades and notes whose row moved since, and the day's own notes, whose
/// words can change without the row showing it.
struct WarmPlan: Sendable {
    static let fullEvery: TimeInterval = 6 * 3600
    /// The least time between two passes: the store is for when the journal is out of reach, and
    /// the screens in use fetch for themselves.
    static let spacing: TimeInterval = 60
    /// How many details one pass fetches at most, of each kind.
    static let limit = 30

    private var fullDay = ""
    private var fullAt = Date.distantPast
    private var trades: [Int: TradeRow] = [:]
    private var notes: [Int: JournalRow] = [:]

    func isFull(day: String, now: Date) -> Bool {
        day != fullDay || now.timeIntervalSince(fullAt) >= Self.fullEvery
    }

    func tradesToFetch(_ rows: [TradeRow]) -> [TradeRow] {
        rows.prefix(Self.limit).filter { trades[$0.id] != $0 }
    }

    func notesToFetch(_ rows: [JournalRow], day: String) -> [JournalRow] {
        rows.prefix(Self.limit).filter { $0.date == day || notes[$0.id] != $0 }
    }

    mutating func kept(_ row: TradeRow) { trades[row.id] = row }
    mutating func kept(_ row: JournalRow) { notes[row.id] = row }

    /// A full pass starts: everything is fetched again.
    mutating func startFull() {
        trades = [:]
        notes = [:]
    }

    mutating func finishedFull(day: String, now: Date) {
        fullDay = day
        fullAt = now
    }

    /// How long to wait before the next pass after one that ended at `last`.
    nonisolated static func wait(last: Date?, now: Date) -> TimeInterval {
        guard let last else { return 0 }
        return min(spacing, max(0, spacing - now.timeIntervalSince(last)))
    }
}
