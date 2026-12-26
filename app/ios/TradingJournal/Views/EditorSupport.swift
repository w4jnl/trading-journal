// What the editors share: words typed on the phone are not dropped by a swipe or a stray Cancel,
// and the day plan's stop time as a time of day.
import SwiftUI

/// The Cancel button of an editor, and what stands between a swipe down and the words in it:
/// with nothing changed since the sheet opened both close it, otherwise the sheet stays and
/// Cancel asks first.
struct DiscardGuard: ViewModifier {
    let dirty: Bool
    var onDiscard: () -> Void = {}
    @Environment(\.dismiss) private var dismiss
    @State private var asking = false

    func body(content: Content) -> some View {
        content
            .interactiveDismissDisabled(dirty)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") { if dirty { asking = true } else { dismiss() } }
                }
            }
            .confirmationDialog("Discard the changes?", isPresented: $asking, titleVisibility: .visible) {
                Button("Discard", role: .destructive) {
                    onDiscard()
                    dismiss()
                }
            }
    }
}

extension View {
    /// Goes inside the editor's NavigationStack, in place of its own Cancel button.
    func discardGuard(_ dirty: Bool, onDiscard: @escaping () -> Void = {}) -> some View {
        modifier(DiscardGuard(dirty: dirty, onDiscard: onDiscard))
    }
}

/// The plan's stop time between the wire's "HH:MM" and the picker's Date: a time of day in the
/// trading timezone with no day to it, so the picker works in GMT on the epoch's day and no
/// clock change can move it.
enum StopTime {
    nonisolated static func date(_ s: String) -> Date? {
        let parts = s.trimmingCharacters(in: .whitespaces).split(separator: ":", omittingEmptySubsequences: false)
        guard parts.count == 2, parts.allSatisfy({ (1...2).contains($0.count) && $0.allSatisfy(\.isNumber) }),
              let h = Int(parts[0]), let m = Int(parts[1]), h < 24, m < 60 else { return nil }
        return Date(timeIntervalSince1970: TimeInterval(h * 3600 + m * 60))
    }

    nonisolated static func text(_ d: Date) -> String {
        let minutes = Int((d.timeIntervalSince1970 / 60).rounded(.down)) % 1440
        let m = minutes < 0 ? minutes + 1440 : minutes
        return String(format: "%02d:%02d", m / 60, m % 60)
    }

    /// "9:30" as "09:30"; anything that is no time is none.
    nonisolated static func clean(_ s: String) -> String { date(s).map(text) ?? "" }
}
