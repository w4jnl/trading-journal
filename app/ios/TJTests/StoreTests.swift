// The store of the journal's answers: keys, the round trip, eviction, and the client reading
// through it when the journal is out of reach. The transport is a URLProtocol the test answers.
import Foundation
import Testing
@testable import TradingJournal

struct StoreTests {
    private func temp() -> URL {
        FileManager.default.temporaryDirectory.appending(path: "tj-store-\(UUID().uuidString)", directoryHint: .isDirectory)
    }

    @Test func keyIsThePathAndTheQueryInOrderWithoutRefresh() {
        #expect(Store.key("/today") == "/today")
        #expect(Store.key("/today", query: [URLQueryItem(name: "refresh", value: "1")]) == "/today", "refresh asks for fresh numbers, not for something else")
        let a = Store.key("/trades", query: [URLQueryItem(name: "page", value: "1"), URLQueryItem(name: "from", value: "2026-10-01")])
        let b = Store.key("/trades", query: [URLQueryItem(name: "from", value: "2026-10-01"), URLQueryItem(name: "page", value: "1")])
        #expect(a == b && a == "/trades?from=2026-10-01&page=1")
        #expect(Store.scope(serverURL: "https://j.example.net", key: "tj_a") != Store.scope(serverURL: "https://j.example.net", key: "tj_b"))
        #expect(Store.hash("x").count == 32)
    }

    @Test func keepsAnAnswerWithItsTimeAndForgetsOnWipe() async throws {
        let dir = temp()
        defer { try? FileManager.default.removeItem(at: dir) }
        let s = Store(dir: dir, cap: 1 << 20, maxAge: 30 * 86400)
        let none = await s.get("/today")
        #expect(none == nil)
        let at = Date(timeIntervalSince1970: 1_792_000_000)
        await s.put("/today", Data("{\"v\":1}".utf8), at: at)
        let (data, when) = try #require(await s.get("/today"))
        #expect(String(decoding: data, as: UTF8.self) == "{\"v\":1}" && when == at)
        let bytes = await s.bytes, count = await s.count
        #expect(bytes == 7 && count == 1)

        // a second store on the same directory reads the index back
        let again = Store(dir: dir, cap: 1 << 20, maxAge: 30 * 86400)
        let reread = await again.get("/today")
        #expect(reread?.1 == at)

        await s.wipe()
        let gone = await s.get("/today"), left = await s.bytes
        #expect(gone == nil && left == 0)
    }

    @Test func theLeastRecentlyUsedLeavesOverTheCap() async throws {
        let dir = temp()
        defer { try? FileManager.default.removeItem(at: dir) }
        let s = Store(dir: dir, cap: 12)
        await s.put("a", Data("aaaaa".utf8), at: Date(timeIntervalSinceNow: -30))
        await s.put("b", Data("bbbbb".utf8), at: Date(timeIntervalSinceNow: -20))
        _ = await s.get("a") // a is now the one used last
        await s.put("c", Data("ccccc".utf8))
        let b = await s.get("b"), a = await s.get("a"), c = await s.get("c"), total = await s.bytes
        #expect(b == nil, "b was used least recently")
        #expect(a != nil && c != nil)
        #expect(total == 10)
    }

    @Test func sweepDropsWhatIsTooOld() async throws {
        let dir = temp()
        defer { try? FileManager.default.removeItem(at: dir) }
        let s = Store(dir: dir, cap: 1 << 20, maxAge: 30 * 86400)
        await s.put("old", Data("o".utf8), at: Date(timeIntervalSinceNow: -40 * 86400))
        await s.put("new", Data("n".utf8))
        await s.sweep()
        let old = await s.get("old"), new = await s.get("new")
        #expect(old == nil && new != nil)
    }

    @Test func draftsRoundTrip() throws {
        let d = try #require(UserDefaults(suiteName: "tj-tests-drafts-\(UUID().uuidString)"))
        let key = Drafts.key(entry: 7)
        #expect(Drafts.load(JournalUpdate.self, key, defaults: d) == nil)
        let e = try Fixtures.load(JournalDetail.self, "journal_detail")
        var u = JournalUpdate(e)
        u.body = "half a thought"
        u.mistakes = ["chased"]
        Drafts.save(u, key, defaults: d)
        let kept = try #require(Drafts.load(JournalUpdate.self, key, defaults: d))
        #expect(kept.value == u && abs(kept.at.timeIntervalSinceNow) < 5)
        Drafts.clear(key, defaults: d)
        #expect(Drafts.load(JournalUpdate.self, key, defaults: d) == nil)

        var make = JournalCreate(scope: .trade, body: "x", tag: .bad, tradeId: 5)
        make.emotions = ["rushed"]
        let newKey = Drafts.key(new: .trade, date: nil, tradeId: 5)
        Drafts.save(make, newKey, defaults: d)
        #expect(Drafts.load(JournalCreate.self, newKey, defaults: d)?.value == make)
        #expect(Drafts.key(new: .day, date: "2026-10-16", tradeId: nil) != newKey)
    }

    @Test func loadedReadsThroughToItsValue() {
        let l = Loaded(value: [1, 2, 3], asOf: nil)
        #expect(l.count == 3 && !l.isStale)
        let m = l.map(\.count)
        #expect(m.value == 3 && m.asOf == nil)
        let stale = Loaded(value: "x", asOf: .now)
        #expect(stale.isStale)
    }
}

/// The transport under test: every request is answered by `handler`.
final class FakeTransport: URLProtocol {
    nonisolated(unsafe) static var handler: (@Sendable (URLRequest) -> Result<(Int, Data), URLError>)?
    nonisolated(unsafe) static var requests = 0

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }

    override func startLoading() {
        Self.requests += 1
        guard let handler = Self.handler, let url = request.url else {
            client?.urlProtocol(self, didFailWithError: URLError(.badURL))
            return
        }
        switch handler(request) {
        case .success(let (code, data)):
            let resp = HTTPURLResponse(url: url, statusCode: code, httpVersion: nil, headerFields: ["Content-Type": "application/json"])!
            client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
            client?.urlProtocol(self, didLoad: data)
            client?.urlProtocolDidFinishLoading(self)
        case .failure(let error):
            client?.urlProtocol(self, didFailWithError: error)
        }
    }

    override func stopLoading() {}
}

/// What the transport was asked, for a test to look back at.
final class RequestLog: @unchecked Sendable {
    private let lock = NSLock()
    private var lines: [String] = []

    func add(_ r: URLRequest) {
        let line = "\(r.httpMethod ?? "") \(r.url?.path() ?? "") \(r.value(forHTTPHeaderField: "Authorization") ?? "")"
        lock.withLock { lines.append(line) }
    }

    /// The requests to one path of the API ("/today").
    func count(_ path: String) -> Int { lock.withLock { lines.filter { $0.split(separator: " ")[1] == "/api/v1" + path }.count } }
    func has(_ line: String) -> Bool { lock.withLock { lines.contains(line) } }
}

/// Waits that are over when the test says so.
actor Waits {
    private(set) var asked: [Duration] = []
    private var waiting: [CheckedContinuation<Void, Never>] = []

    func pause(_ d: Duration) async {
        asked.append(d)
        await withCheckedContinuation { waiting.append($0) }
    }

    var count: Int { waiting.count }

    func end() {
        let w = waiting
        waiting = []
        for c in w { c.resume() }
    }
}

@MainActor
@Suite(.serialized) // one transport
struct ClientStoreTests {
    /// A client on a test pairing and a store of its own; the settings are put back after.
    private func client(waits: Waits? = nil, _ body: (Client) async throws -> Void) async throws {
        let root = FileManager.default.temporaryDirectory.appending(path: "tj-client-\(UUID().uuidString)", directoryHint: .isDirectory)
        defer { try? FileManager.default.removeItem(at: root) }
        let s = Settings()
        let url = s.serverURL, key = s.apiKey, registered = s.registered, user = s.user
        defer { s.serverURL = url; s.apiKey = key; s.registered = registered; s.user = user }
        s.serverURL = "http://journal.test"
        s.apiKey = "tj_test"
        FakeTransport.requests = 0
        let c: Client
        if let waits {
            c = Client(settings: s, storeRoot: root, protocolClasses: [FakeTransport.self], pause: { await waits.pause($0) })
        } else {
            c = Client(settings: s, storeRoot: root, protocolClasses: [FakeTransport.self])
        }
        defer { c.stop() } // no warm-up of this one counts in the next
        try await body(c)
        await waits?.end()
    }

    /// Lets the client's tasks run until something holds; the limit only ends a test that failed.
    private func until(_ what: Comment, _ done: () async -> Bool) async {
        for _ in 0..<2000 {
            if await done() { return }
            try? await Task.sleep(for: .milliseconds(10))
        }
        Issue.record(what)
    }

    /// Answers each path with its captured fixture; 404 for the rest.
    private func fixtures(_ log: RequestLog) throws -> @Sendable (URLRequest) -> Result<(Int, Data), URLError> {
        var answers: [String: Data] = [:]
        for (path, name) in [("/today", "today"), ("/trades", "trades"), ("/journal", "journal"), ("/accounts", "accounts"), ("/equity", "equity"),
                             ("/nudges", "nudges"), ("/stats/daily", "stats_daily"), ("/journal/labels", "journal_labels"), ("/strategies", "strategies"), ("/digest", "digest")] {
            answers["/api/v1" + path] = try Fixtures.data(name)
        }
        let kept = answers
        return { r in
            log.add(r)
            if let d = kept[r.url?.path() ?? ""] { return .success((200, d)) }
            return .success((404, Data(#"{"error":"no such thing"}"#.utf8)))
        }
    }

    @Test func aLiveAnswerIsKeptAndStandsInWhenTheJournalIsOutOfReach() async throws {
        try await client { c in
            let trades = try Fixtures.data("trades")
            FakeTransport.handler = { _ in .success((200, trades)) }
            let live = try await c.trades(.init())
            #expect(!live.isStale && !live.items.isEmpty)

            FakeTransport.handler = { _ in .failure(URLError(.notConnectedToInternet)) }
            let kept = try await c.trades(.init())
            #expect(kept.isStale && kept.items.count == live.items.count)
            #expect(kept.asOf.map { abs($0.timeIntervalSinceNow) < 10 } == true)

            // another page was never kept: the loss of reach is the error
            await #expect(throws: URLError.self) { _ = try await c.trades(.init(page: 2)) }

            // an answer from the journal is not a loss of reach, whatever it says
            FakeTransport.handler = { _ in .success((404, Data(#"{"error":"nope"}"#.utf8))) }
            await #expect(throws: TJError.http(404, "nope")) { _ = try await c.trades(.init()) }

            // a gateway with no journal behind it is
            FakeTransport.handler = { _ in .success((502, Data())) }
            let gateway = try await c.trades(.init())
            #expect(gateway.isStale)
        }
    }

    @Test func todayIsKeptAndReadBackAsStale() async throws {
        try await client { c in
            let today = try Fixtures.data("today")
            FakeTransport.handler = { _ in .success((200, today)) }
            await c.refreshToday()
            #expect(c.today != nil && c.todayAsOf == nil)

            FakeTransport.handler = { _ in .failure(URLError(.cannotConnectToHost)) }
            await c.refreshToday()
            #expect(c.today != nil && c.todayAsOf != nil, "the kept day stands in, marked as kept")
        }
    }

    @Test func imagesAreKept() async throws {
        try await client { c in
            let png = Data([0x89, 0x50, 0x4E, 0x47])
            FakeTransport.handler = { _ in .success((200, png)) }
            let first = try await c.image("/api/v1/trades/5/chart.png")
            #expect(first == png)
            let after = FakeTransport.requests
            let second = try await c.image("/api/v1/trades/5/chart.png")
            #expect(second == png)
            #expect(FakeTransport.requests == after, "a fresh image is not fetched again")
            FakeTransport.handler = { _ in .failure(URLError(.notConnectedToInternet)) }
            let offline = try await c.image("/api/v1/trades/5/chart.png")
            #expect(offline == png)
        }
    }

    @Test func signingOutForgetsTheStore() async throws {
        try await client { c in
            let trades = try Fixtures.data("trades")
            FakeTransport.handler = { _ in .success((200, trades)) }
            _ = try await c.trades(.init())
            let before = await c.storedBytes()
            #expect(before > 0)
            await c.clearStore()
            let after = await c.storedBytes()
            #expect(after == 0)
        }
    }

    // MARK: signing out

    @Test func signingOutForgetsThePhoneOnTheServer() async throws {
        try await client { c in
            let log = RequestLog()
            FakeTransport.handler = { r in log.add(r); return .success((200, Data("{}".utf8))) }
            c.settings.registered = "http://journal.test|aaaa1111"
            c.signOut()
            #expect(!c.settings.isPaired && c.settings.registered == nil && c.connection == .off, "the phone is signed out before the server answers")
            await c.forgetting?.value
            #expect(log.has("DELETE /api/v1/devices/aaaa1111 Bearer tj_test"), "with the key and the token it had")
        }
    }

    @Test func signingOutDoesNotWaitForAServerOutOfReach() async throws {
        try await client { c in
            FakeTransport.handler = { _ in .failure(URLError(.cannotConnectToHost)) }
            c.settings.registered = "http://journal.test|aaaa1111"
            c.signOut()
            #expect(!c.settings.isPaired && c.settings.registered == nil && c.today == nil)
            await c.forgetting?.value
            #expect(!c.settings.isPaired)
        }
    }

    @Test func signingOutUnregisteredAsksNothing() async throws {
        try await client { c in
            let log = RequestLog()
            FakeTransport.handler = { r in log.add(r); return .success((200, Data("{}".utf8))) }
            c.settings.registered = "http://other.test|aaaa1111"
            c.signOut()
            #expect(c.forgetting == nil && log.count("/devices/aaaa1111") == 0, "another server's token is not ours to forget")
        }
    }

    // MARK: following the server's version

    @Test func aRunOfVersionsIsOneAnnouncementAndOneFetch() async throws {
        let waits = Waits()
        try await client(waits: waits) { c in
            let log = RequestLog()
            FakeTransport.handler = try fixtures(log)
            for v in 90_001...90_004 { c.heard(v) }
            #expect(c.version == 90_004 && c.published == 0, "heard at once, announced later")
            await until("the run never waited") { await waits.count == 4 }
            #expect(log.count("/today") == 0)
            await waits.end() // three were given up when the next event came
            await until("never announced") { c.published == 90_004 }
            await until("Today was not fetched") { log.count("/today") == 1 && c.today != nil }
            c.heard(90_004)
            let asked = await waits.count
            #expect(asked == 0 && c.published == 90_004, "the same version is no news")
            #expect(log.count("/today") == 1)
        }
    }

    @Test func aVersionDuringTheFetchLeadsToAnother() async throws {
        let waits = Waits()
        try await client(waits: waits) { c in
            let log = RequestLog()
            let answer = try fixtures(log)
            let held = DispatchSemaphore(value: 0)
            FakeTransport.handler = { r in
                if r.url?.path() == "/api/v1/today", log.count("/today") == 0 { // the first fetch hangs until the test lets it go
                    let a = answer(r)
                    _ = held.wait(timeout: .now() + 20)
                    return a
                }
                return answer(r)
            }
            c.heard(90_001)
            await until("the run never waited") { await waits.count == 1 }
            await waits.end()
            await until("the first fetch never went out") { log.count("/today") == 1 }
            c.heard(90_002)
            await until("the second run never waited") { await waits.count == 1 }
            await waits.end()
            await until("never announced") { c.published == 90_002 }
            #expect(log.count("/today") == 1, "one fetch at a time")
            held.signal()
            await until("the change during the fetch was lost") { log.count("/today") == 2 }
        }
    }

    @Test func aVersionTheAppLeftOnIsAnnouncedOnItsReturn() async throws {
        let waits = Waits()
        try await client(waits: waits) { c in
            FakeTransport.handler = try fixtures(RequestLog())
            c.heard(90_001)
            await until("the run never waited") { await waits.count == 1 }
            c.stop()
            await waits.end()
            #expect(c.version == 90_001 && c.published == 0)
            c.heard(90_001) // the stream says its version again when it opens
            await until("the run never waited") { await waits.count == 1 }
            await waits.end()
            await until("the change was lost") { c.published == 90_001 }
        }
    }

    @Test func startingTwiceConnectsOnce() async throws {
        let waits = Waits() // the backoff after the fake stream ends
        try await client(waits: waits) { c in
            let log = RequestLog()
            FakeTransport.handler = try fixtures(log)
            c.start() // the root view appears
            c.start() // the scene becomes active
            await until("never connected") { log.count("/events") >= 1 && log.count("/today") >= 1 && c.today != nil }
            #expect(log.count("/events") == 1 && log.count("/today") == 1)
        }
    }

    @Test func aRequestTheAppGaveUpOnIsNoLossOfReach() {
        #expect(!Client.isReachability(URLError(.cancelled)) && Client.isCancelled(URLError(.cancelled)))
        #expect(Client.isReachability(URLError(.timedOut)) && !Client.isCancelled(URLError(.timedOut)))
        #expect(Client.isCancelled(CancellationError()))
    }

    // MARK: the warm-up

    @Test func theAccountsTabFindsWhatTheWarmUpKept() async throws {
        let waits = Waits()
        try await client(waits: waits) { c in
            let log = RequestLog()
            FakeTransport.handler = try fixtures(log)
            await c.refreshToday()
            await until("the warm-up never ran") { log.count("/digest") == 1 } // after the accounts and the equity
            FakeTransport.handler = { _ in .failure(URLError(.notConnectedToInternet)) }
            let accounts = try await c.accounts()
            let equity = try await c.equity()
            #expect(accounts.isStale && !accounts.value.isEmpty && equity.isStale)
        }
    }

    @Test func theLastPageOfNotesOffersNoMore() {
        let f = Client.JournalFilter()
        #expect(f.mayHaveMore(after: 50) && !f.mayHaveMore(after: 49) && !f.mayHaveMore(after: 0))
    }
}
