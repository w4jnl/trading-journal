// How changes become fetches: when a run of version events is announced, one reload at a time with
// none lost, and what a warm-up fetches again. Pure decisions, no clock and no network.
import Foundation
import Testing
@testable import TradingJournal

struct RefreshTests {
    /// #expect cannot call a mutating member itself.
    private func begins(_ c: inout Coalescer) -> Bool { c.begin() }

    @Test func aRunIsAnnouncedAfterItsLastEventButNotForeverLater() {
        #expect(Burst.wait(elapsed: .zero) == .milliseconds(500))
        #expect(Burst.wait(elapsed: .milliseconds(1400)) == .milliseconds(500))
        #expect(Burst.wait(elapsed: .milliseconds(1800)) == .milliseconds(200), "two seconds after the first event it goes out")
        #expect(Burst.wait(elapsed: .seconds(5)) == .zero)
    }

    @Test func aChangeDuringAFetchLeadsToOneMore() {
        var c = Coalescer()
        let b1 = begins(&c)
        #expect(!b1, "nothing changed: nothing to fetch")
        c.change()
        c.change()
        let b2 = begins(&c)
        #expect(b2, "two changes, one fetch")
        let b3 = begins(&c)
        #expect(!b3, "one at a time")
        c.change()
        c.change()
        let b4 = begins(&c)
        #expect(!b4, "still running")
        c.end()
        let b5 = begins(&c)
        #expect(b5, "what came meanwhile is fetched, once")
        c.end()
        let b6 = begins(&c)
        #expect(!b6)
    }

    @Test func aHiddenScreenWaitsUntilItShows() {
        var c = Coalescer()
        c.paused = true
        c.change()
        let b7 = begins(&c)
        #expect(!b7)
        c.paused = false
        let b8 = begins(&c)
        #expect(b8, "the change was not lost")
        c.end()
        c.change()
        c.paused = true
        let b9 = begins(&c)
        #expect(!b9 && c.pending)
    }

    @MainActor @Test func theReloaderRunsAgainForAChangeInFlight() async {
        let r = Reloader()
        var runs = 0
        func work() async {
            runs += 1
            if runs == 1 { r.changed(work) } // the journal moved while this one was fetching
        }
        r.changed(work)
        await r.task?.value
        #expect(runs == 2)
        r.show(false, work)
        r.changed(work)
        await r.task?.value
        #expect(runs == 2, "not showing: nothing is fetched")
        r.show(true, work)
        await r.task?.value
        #expect(runs == 3)
    }

    @Test func aWarmUpFetchesOnlyWhatMoved() throws {
        let trades = try Fixtures.load(TradeList.self, "trades").items
        let notes = try Fixtures.load(JournalList.self, "journal").items
        let day = "2099-01-01", now = Date(timeIntervalSince1970: 1_792_000_000)
        var p = WarmPlan()
        #expect(p.isFull(day: day, now: now), "the first pass fetches it all")
        p.startFull()
        #expect(p.tradesToFetch(trades).count == min(trades.count, WarmPlan.limit) && p.notesToFetch(notes, day: day).count == notes.count)
        for t in trades { p.kept(t) }
        for n in notes { p.kept(n) }
        p.finishedFull(day: day, now: now)
        #expect(!p.isFull(day: day, now: now.addingTimeInterval(60)))
        #expect(p.tradesToFetch(trades).isEmpty && p.notesToFetch(notes, day: day).isEmpty)

        var moved = trades
        moved[0].netPnl = (moved[0].netPnl ?? 0) + 1
        #expect(p.tradesToFetch(moved).map(\.id) == [trades[0].id])
        #expect(p.notesToFetch(notes, day: notes[0].date).contains { $0.id == notes[0].id }, "the day's own notes always: their words change past the snippet")
        #expect(p.isFull(day: "2099-01-02", now: now.addingTimeInterval(60)), "a new day starts over")
        #expect(p.isFull(day: day, now: now.addingTimeInterval(WarmPlan.fullEvery)))
    }

    @Test func passesKeepTheirDistance() {
        let now = Date(timeIntervalSince1970: 1_792_000_000)
        #expect(WarmPlan.wait(last: nil, now: now) == 0)
        #expect(WarmPlan.wait(last: now.addingTimeInterval(-20), now: now) == 40)
        #expect(WarmPlan.wait(last: now.addingTimeInterval(-90), now: now) == 0)
        #expect(WarmPlan.wait(last: now.addingTimeInterval(3600), now: now) == 60, "a clock set back does not stall it")
    }
}

struct StaleBannerTests {
    @Test func connectingIsNotOutOfReach() {
        #expect(StaleBanner.text("09:12", .connecting) == "Last known 09:12, connecting")
        #expect(StaleBanner.text("09:12", .down(since: .now)) == "Last known 09:12: the journal is out of reach")
        #expect(StaleBanner.text("09:12", .live) == "Last known 09:12")
        #expect(!StaleBanner.isTrouble(.connecting) && StaleBanner.isTrouble(.down(since: .now)))
    }

    @MainActor @Test func anErrorShowsOnlyOverNothing() {
        #expect(LoadState.error(TJError.http(500, "no"), showing: false) == "no")
        #expect(LoadState.error(TJError.http(500, "no"), showing: true) == nil)
        #expect(LoadState.error(URLError(.cancelled), showing: false) == nil, "the app gave up on it itself")
    }
}
