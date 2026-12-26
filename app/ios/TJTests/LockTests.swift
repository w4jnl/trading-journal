// The app lock's pure decisions: when a return to the foreground asks, what Settings offers.
import Foundation
import LocalAuthentication
import SwiftUI
import Testing
@testable import TradingJournal

struct LockTests {
    private func lock(since: Duration?, sameDay: Bool = true, grace: LockGrace = .after(.seconds(60)), enabled: Bool = true, onLaunch: Bool = true, launching: Bool = false) -> Bool {
        LockPolicy.shouldLock(since: since, sameDay: sameDay, grace: grace, enabled: enabled, onLaunch: onLaunch, launching: launching)
    }

    @Test func offMeansNeverLocked() {
        #expect(!lock(since: .seconds(3600), grace: .after(.zero), enabled: false, launching: true))
        #expect(!lock(since: nil, grace: .after(.zero), enabled: false))
        #expect(!lock(since: .seconds(90000), sameDay: false, grace: .untilTomorrow, enabled: false))
    }

    @Test func aColdStartFollowsLockOnLaunch() {
        #expect(lock(since: nil, launching: true))
        #expect(lock(since: .seconds(1), launching: true), "Lock on launch never trusts a grace")
        #expect(!lock(since: nil, onLaunch: false, launching: true), "nothing remembered: nothing to measure")
        #expect(!lock(since: .seconds(30), onLaunch: false, launching: true), "a remembered background inside the grace: a cold start is a return")
        #expect(lock(since: .seconds(61), onLaunch: false, launching: true))
    }

    @Test func theGraceIsMeasuredFromTheBackground() {
        #expect(!lock(since: .seconds(59)))
        #expect(lock(since: .seconds(60)), "the boundary locks")
        #expect(lock(since: .seconds(3600)))
        #expect(lock(since: .zero, grace: .after(.zero), onLaunch: false), "Immediately is grace zero")
        #expect(lock(since: .seconds(-5)), "a clock that went backwards locks rather than trusts")
        #expect(!lock(since: .seconds(86399), grace: .after(.seconds(86400))) && lock(since: .seconds(86400), grace: .after(.seconds(86400))))
    }

    @Test func untilTomorrowAsksOnceADay() {
        #expect(!lock(since: .seconds(8 * 3600), sameDay: true, grace: .untilTomorrow), "away all afternoon, still today: no prompt")
        #expect(lock(since: .seconds(60), sameDay: false, grace: .untilTomorrow), "a minute across midnight: the day changed")
        #expect(lock(since: .seconds(3 * 86400), sameDay: false, grace: .untilTomorrow))
        #expect(!lock(since: nil, sameDay: false, grace: .untilTomorrow), "inactive never locks, whatever the day")
        #expect(LockGrace(seconds: LockPolicy.untilTomorrow) == .untilTomorrow && LockGrace(seconds: 300) == .after(.seconds(300)))
    }

    @Test func goingInactiveNeverLocks() {
        #expect(!lock(since: nil, grace: .after(.zero)), "Control Center, a call, the Face ID sheet: no background, no lock")
    }

    @Test func gracesAreOrderedAndHoldTheDefault() {
        let s = LockPolicy.graces.map(\.seconds)
        let timed = s.filter { $0 >= 0 }
        #expect(timed == timed.sorted() && timed.first == 0 && timed.last == 86400)
        #expect(s.last == LockPolicy.untilTomorrow, "the once-a-day choice closes the list")
        #expect(s.contains(LockPolicy.defaultGrace))
        #expect(Set(s).count == s.count)
    }

    @Test func biometryNames() {
        #expect(LockPolicy.label(.faceID) == "Face ID" && LockPolicy.symbol(.faceID) == "faceid")
        #expect(LockPolicy.label(.touchID) == "Touch ID" && LockPolicy.symbol(.touchID) == "touchid")
        #expect(LockPolicy.label(.none) == "passcode" && LockPolicy.symbol(.none) == "lock.fill")
    }

    @MainActor @Test func lockSettingsDefaultOffAndKeepAChoice() {
        let d = UserDefaults.standard
        let keys = ["lockEnabled", "lockGraceSeconds", "lockOnLaunch"]
        let before = keys.map { ($0, d.object(forKey: $0)) }
        defer { for (k, v) in before { if let v { d.set(v, forKey: k) } else { d.removeObject(forKey: k) } } }
        for k in keys { d.removeObject(forKey: k) }
        let fresh = Settings()
        #expect(!fresh.lockEnabled, "a fresh install asks for nothing")
        #expect(fresh.lockGraceSeconds == 60 && fresh.lockGrace == .after(.seconds(60)))
        #expect(fresh.lockOnLaunch)
        fresh.lockEnabled = true
        fresh.lockGraceSeconds = 300
        fresh.lockOnLaunch = false
        let next = Settings()
        #expect(next.lockEnabled && next.lockGraceSeconds == 300 && !next.lockOnLaunch)
    }

    @Test func whatEndedAPromptDecidesWhetherItComesBack() {
        #expect(LockGate.answer(LAError(.userCancel)) == .refused && LockGate.answer(LAError(.authenticationFailed)) == .refused)
        #expect(LockGate.answer(LAError(.systemCancel)) == .interrupted && LockGate.answer(LAError(.notInteractive)) == .interrupted)
        #expect(LockGate.answer(nil) == .refused)
    }

    @Test func hideAmountsReadsTheAppGroupFlag() {
        let d = UserDefaults(suiteName: "nl.w4j.tradingjournal.tests.privacy")!
        d.removePersistentDomain(forName: "nl.w4j.tradingjournal.tests.privacy")
        #expect(!Privacy.hideAmounts(defaults: d, mirror: false), "off by default: the Lock Screen shows the figures")
        #expect(Privacy.hideAmounts(defaults: d, mirror: true), "an extension without the App Group reads the keychain's copy")
        d.set(true, forKey: Privacy.key)
        #expect(Privacy.hideAmounts(defaults: d))
    }
}

/// The gate over a scripted prompt: when it asks, and what waits for the unlock.
@MainActor
struct LockGateTests {
    /// Answers each prompt with the next of `answers`, the last one for good.
    private final class Owner {
        var answers: [LockGate.Answer]
        var asked = 0
        init(_ a: LockGate.Answer...) { answers = a }
        func answer() -> LockGate.Answer {
            asked += 1
            return answers.count > 1 ? answers.removeFirst() : answers[0]
        }
    }

    private func gate(_ o: Owner) -> LockGate { LockGate(ask: { _ in o.answer() }) }

    private func phase(_ g: LockGate, _ p: ScenePhase, enabled: Bool = true, grace: LockGrace = .after(.zero)) async {
        g.scene(p, enabled: enabled, grace: grace, onLaunch: true)
        await g.prompt?.value
    }

    @Test func aCancelledPromptDoesNotComeBackByItself() async {
        let o = Owner(.refused, .refused, .owner), g = gate(o)
        await phase(g, .active)
        #expect(o.asked == 1 && g.locked, "a launch asks")
        await phase(g, .inactive) // the prompt's own bounce
        await phase(g, .active)
        #expect(o.asked == 1 && g.locked, "cancelled: the Unlock button is the way in")
        await phase(g, .background)
        await phase(g, .active)
        #expect(o.asked == 2 && g.locked, "a real return asks again")
        await g.unlock()
        #expect(o.asked == 3 && !g.locked && g.isOpen)
    }

    @Test func stillLockedAfterAShortAbsenceAsks() async {
        let o = Owner(.refused, .owner), g = gate(o)
        await phase(g, .active, grace: .after(.seconds(3600)))
        await phase(g, .background, grace: .after(.seconds(3600)))
        await phase(g, .active, grace: .after(.seconds(3600)))
        #expect(o.asked == 2 && !g.locked, "back within the grace, but it never was unlocked")
    }

    @Test func aPromptTheSystemTookAwayComesBack() async {
        let o = Owner(.interrupted, .owner), g = gate(o)
        await phase(g, .active)
        #expect(o.asked == 1 && g.locked)
        await phase(g, .active)
        #expect(o.asked == 2 && !g.locked)
    }

    @Test func aPairingLinkWaitsForTheUnlock() async throws {
        let pair = try #require(URL(string: "tj://pair?server=https%3A%2F%2Fj.example.net&code=AB7Q-K2MN"))
        let trade = try #require(URL(string: "tj://open/trade/5"))
        let o = Owner(.refused, .owner), g = gate(o)
        #expect(!g.admits(pair), "a cold start: nothing decided yet")
        await phase(g, .active)
        #expect(g.locked && !g.admits(pair) && g.pendingURL == pair)
        #expect(g.admits(trade) && g.pendingURL == pair, "a link that only shows goes through, under the cover")
        #expect(g.takePending() == nil, "still locked")
        await g.unlock()
        #expect(g.isOpen && g.takePending() == pair)
        #expect(g.pendingURL == nil && g.takePending() == nil, "once")
        #expect(g.admits(pair), "open: it goes through at once")
    }

    @Test func aLinkBeforeTheReturnIsDecidedWaits() async throws {
        let pair = try #require(URL(string: "tj://pair?server=https%3A%2F%2Fj.example.net&code=AB7Q-K2MN"))
        let g = gate(Owner(.owner))
        await phase(g, .active, grace: .after(.seconds(3600)))
        await phase(g, .background, grace: .after(.seconds(3600)))
        #expect(!g.admits(pair), "covered: the link can arrive before the scene is active")
        await phase(g, .active, grace: .after(.seconds(3600)))
        #expect(g.takePending() == pair, "within the grace no prompt was needed")
    }

    @Test func withoutTheLockNothingWaits() async throws {
        let pair = try #require(URL(string: "tj://pair"))
        let o = Owner(.refused), g = gate(o)
        await phase(g, .active, enabled: false)
        #expect(g.isOpen && g.admits(pair) && o.asked == 0)
        await phase(g, .inactive, enabled: false)
        #expect(g.admits(pair))
    }
}
