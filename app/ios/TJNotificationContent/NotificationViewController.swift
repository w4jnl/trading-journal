// The notification content extension: the expanded view of a journal push (long press) is the
// NotificationCard, with the live numbers fetched from the journal when it opens. The server's
// address and the key come from the keychain group the app shares. The system's actions under the
// card are forwarded to the app.
import SwiftUI
import UIKit
import UserNotifications
import UserNotificationsUI

@MainActor
@Observable
final class CardModel {
    var push: PushPayload?
    var title = ""
    var subtitle = ""
    var body = ""
    var data: CardData = .loading
    var tz: TimeZone = .current
    private var api: TJAPI? { TJAPI.fromKeychain() }

    func load() async {
        guard let push else { return }
        guard let api else {
            data = .unavailable("open the app once to show the numbers here")
            return
        }
        do {
            switch push.kind {
            case .trade where push.tradeId > 0:
                data = .trade(try await api.get(TradeDetail.self, "/trades/\(push.tradeId)"))
            case .nudge:
                let today = try await api.get(Today.self, "/today")
                tz = today.tz
                if let (a, s) = push.position, let p = today.positions.first(where: { $0.accountId == a && $0.symbol == s }) {
                    data = .position(p)
                } else {
                    data = .today(net: today.stats.net, open: today.positions.isEmpty ? nil : today.unrealized.total, stale: today.unrealized.stale)
                }
            default:
                data = .unavailable("")
            }
        } catch {
            data = .unavailable(error.localizedDescription)
        }
    }
}

final class NotificationViewController: UIViewController, @preconcurrency UNNotificationContentExtension {
    private let model = CardModel()

    override func viewDidLoad() {
        super.viewDidLoad()
        view.backgroundColor = UIColor(hex: 0x0A0A0B)
        let host = UIHostingController(rootView: CardHost(model: model) { [weak self] in self?.grow(to: $0) })
        host.view.backgroundColor = .clear
        host.safeAreaRegions = [] // the card brings its own padding
        addChild(host)
        host.view.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(host.view)
        NSLayoutConstraint.activate([
            host.view.leadingAnchor.constraint(equalTo: view.leadingAnchor),
            host.view.trailingAnchor.constraint(equalTo: view.trailingAnchor),
            host.view.topAnchor.constraint(equalTo: view.topAnchor),
            host.view.bottomAnchor.constraint(equalTo: view.bottomAnchor),
        ])
        host.didMove(toParent: self)
    }

    /// Asks the system for the card's own height: when it first shows, and again when its numbers
    /// arrive and make it taller.
    private func grow(to height: CGFloat) {
        guard height > 0, abs(preferredContentSize.height - height) > 0.5 else { return }
        preferredContentSize = CGSize(width: view.bounds.width, height: height)
    }

    func didReceive(_ notification: UNNotification) {
        let c = notification.request.content
        model.push = PushPayload(c.userInfo)
        model.title = c.title
        model.subtitle = c.subtitle
        model.body = c.body
        model.data = .loading
        Task { await model.load() }
    }

    func didReceive(_ response: UNNotificationResponse, completionHandler completion: @escaping (UNNotificationContentExtensionResponseOption) -> Void) {
        completion(.dismissAndForwardAction) // the app records Seen, appends the note, opens the screen
    }
}

/// The card at the height it needs, from the top: while the system still grows the notification,
/// what does not fit yet is cut at the bottom, never the title.
struct CardHost: View {
    let model: CardModel
    let onHeight: (CGFloat) -> Void

    var body: some View {
        if let push = model.push {
            NotificationCard(push: push, title: model.title, subtitle: model.subtitle, body_: model.body, data: model.data, tz: model.tz)
                .fixedSize(horizontal: false, vertical: true)
                .onGeometryChange(for: CGFloat.self) { $0.size.height } action: { onHeight($0) }
                .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        }
    }
}
