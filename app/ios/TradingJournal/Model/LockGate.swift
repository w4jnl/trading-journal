// The app lock: Face ID (the passcode as fallback) before the app shows anything, after it has
// been away longer than the grace the user chose. A UI gate only; the device key and the server
// are untouched, and the client keeps streaming behind the cover so unlocking shows the present.
// The cover is a second window above the alert level, so sheets and editors hide under it too.
import LocalAuthentication
import SwiftUI
import UIKit

@MainActor
@Observable
final class LockGate {
    /// Nothing shows until the owner authenticates.
    private(set) var locked = false
    /// The content is hidden (app switcher, a call) without asking for anything.
    private(set) var covered = false
    private(set) var authenticating = false
    /// A link that acts (a pairing QR) and came while the content was covered: nothing that
    /// changes state runs under the cover, so it waits for the unlock.
    private(set) var pendingURL: URL?
    /// The prompt the last activation started, for the tests to wait on.
    private(set) var prompt: Task<Void, Never>?
    private var backgroundedAt: ContinuousClock.Instant?
    private var backgroundedOn: Date?
    private var activatedOnce = false
    /// The wall clock of the last background, kept for the next process: a cold start without
    /// "Lock on launch" measures the grace from it.
    private static let rememberedKey = "lockBackgroundedAt"
    private var window: UIWindow?
    /// What came of a prompt. `interrupted` is the system taking it away (it was asked for before
    /// the scene was active, a call came in), not the owner's answer: the next activation asks again.
    enum Answer: Sendable { case owner, refused, interrupted }
    private var interrupted = false
    private let ask: @MainActor (String) async -> Answer

    /// `ask` stands in for the system's prompt in the tests.
    init(ask: @escaping @MainActor (String) async -> Answer = { await LockGate.systemPrompt(reason: $0) }) {
        self.ask = ask
    }

    /// The enrolled biometry, for labels; Face ID on most phones. Read by `readOwner`, not at
    /// every render: each read builds an authentication context.
    private(set) var biometry: LABiometryType = .none
    /// False on a phone without a passcode: there is nothing to ask, so the lock cannot be turned on.
    private(set) var canAuthenticate = false
    private var ownerRead = false

    /// Looks up what the phone can ask with: when Settings opens, and again at every return to
    /// the front, since a passcode or a face may have been set up meanwhile.
    func readOwner() {
        ownerRead = true
        let c = LAContext()
        _ = c.canEvaluatePolicy(.deviceOwnerAuthenticationWithBiometrics, error: nil)
        biometry = c.biometryType
        canAuthenticate = LAContext().canEvaluatePolicy(.deviceOwnerAuthentication, error: nil)
    }

    /// The content shows: the app has been active, is not locked and not covered.
    var isOpen: Bool { activatedOnce && !locked && !covered }

    /// Whether a link may be followed now. One that acts and comes under the cover is kept, and
    /// `takePending` hands it out once after the unlock.
    func admits(_ url: URL) -> Bool {
        guard !isOpen, Route.parse(url)?.acts == true else { return true }
        pendingURL = url
        return false
    }

    func takePending() -> URL? {
        guard isOpen else { return nil }
        defer { pendingURL = nil }
        return pendingURL
    }

    /// The scene's phase changed; the lock follows the user's settings.
    func scene(_ phase: ScenePhase, settings: Settings) {
        scene(phase, enabled: settings.lockEnabled, grace: settings.lockGrace, onLaunch: settings.lockOnLaunch)
    }

    func scene(_ phase: ScenePhase, enabled: Bool, grace: LockGrace, onLaunch: Bool) {
        switch phase {
        case .background:
            backgroundedAt = .now
            backgroundedOn = .now
            UserDefaults.standard.set(backgroundedOn, forKey: Self.rememberedKey)
            covered = enabled
        case .inactive:
            covered = enabled // the switcher's thumbnail; never a prompt from here
        case .active:
            var since: Duration?
            var sameDay = true
            if let backgroundedAt, let backgroundedOn {
                since = ContinuousClock.now - backgroundedAt
                sameDay = Calendar.current.isDateInToday(backgroundedOn)
            } else if !activatedOnce, let remembered = UserDefaults.standard.object(forKey: Self.rememberedKey) as? Date {
                since = .seconds(Date.now.timeIntervalSince(remembered))
                sameDay = Calendar.current.isDateInToday(remembered)
            }
            let launching = !activatedOnce
            if LockPolicy.shouldLock(since: since, sameDay: sameDay, grace: grace, enabled: enabled, onLaunch: onLaunch, launching: launching) {
                locked = true
            }
            if enabled || ownerRead { readOwner() }
            activatedOnce = true
            backgroundedAt = nil
            backgroundedOn = nil
            covered = false
            // The prompt itself takes the scene through inactive and back: asking on every
            // activation would ask again the moment the owner cancels. Only a launch or a return
            // from the background asks; otherwise the cover's Unlock button is the way in.
            if locked, !authenticating, launching || since != nil || interrupted { prompt = Task { await unlock() } }
        @unknown default:
            break
        }
        show(locked || covered)
    }

    /// Asks the owner; on success the cover comes down.
    func unlock() async {
        guard !authenticating else { return }
        authenticating = true
        defer { authenticating = false }
        let answer = await ask("Unlock the journal.")
        interrupted = answer == .interrupted
        if answer == .owner {
            locked = false
            show(covered)
        }
    }

    /// Asks for the owner, whatever the lock's state: Settings does before it turns the lock on or off.
    func authenticate(reason: String) async -> Bool { await ask(reason) == .owner }

    /// Face ID, Touch ID or the passcode, whichever the phone has; the owner when it has none.
    private static func systemPrompt(reason: String) async -> Answer {
        let ctx = LAContext()
        guard ctx.canEvaluatePolicy(.deviceOwnerAuthentication, error: nil) else { return .owner }
        return await withCheckedContinuation { k in
            ctx.evaluatePolicy(.deviceOwnerAuthentication, localizedReason: reason) { ok, error in
                k.resume(returning: ok ? .owner : LockGate.answer(error))
            }
        }
    }

    nonisolated static func answer(_ error: Error?) -> Answer {
        switch (error as? LAError)?.code {
        case .systemCancel, .appCancel, .notInteractive: .interrupted
        default: .refused
        }
    }

    private func show(_ on: Bool) {
        if on {
            guard window == nil else { return }
            let scenes = UIApplication.shared.connectedScenes.compactMap { $0 as? UIWindowScene }
            guard let scene = scenes.first(where: { $0.activationState == .foregroundActive || $0.activationState == .foregroundInactive }) ?? scenes.first else { return }
            let w = UIWindow(windowScene: scene)
            w.windowLevel = .alert + 1
            w.rootViewController = UIHostingController(rootView: LockScreen(gate: self))
            w.isHidden = false
            window = w
        } else {
            window?.isHidden = true
            window = nil
        }
    }
}

/// What the cover shows: the brand, the biometry's glyph, Unlock when locked. No figures.
struct LockScreen: View {
    let gate: LockGate

    var body: some View {
        ZStack(alignment: .top) {
            Brand.bg.ignoresSafeArea()
            Rectangle().fill(Brand.accent).frame(height: 4).ignoresSafeArea(edges: .top)
            VStack(spacing: 20) {
                Spacer()
                Image(systemName: gate.locked ? LockPolicy.symbol(gate.biometry) : "lock.fill")
                    .font(.system(size: 44, weight: .light))
                    .foregroundStyle(Brand.accent)
                    .accessibilityHidden(true)
                Text("Trade Log").font(Brand.mono(22, bold: true)).foregroundStyle(Brand.fg)
                if gate.locked {
                    Button {
                        Task { await gate.unlock() }
                    } label: {
                        Text(gate.authenticating ? "Unlocking…" : "Unlock").font(Brand.text(16, weight: .semibold)).frame(minWidth: 160)
                    }
                    .buttonStyle(.borderedProminent)
                    .tint(Brand.accent)
                    .disabled(gate.authenticating)
                    .padding(.top, 8)
                }
                Spacer()
                Spacer()
            }
        }
    }
}
