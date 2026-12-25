// The web app's components in SwiftUI: cards, pills, P&L chips, stat strips and the heat cell.
// Views compose these and never style a number themselves.
import SwiftUI

/// A bordered panel on the elevated background, 16 pt padding, an optional keyline on the left.
struct Card<Content: View>: View {
    var keyline: Color?
    @ViewBuilder var content: () -> Content

    init(keyline: Color? = nil, @ViewBuilder content: @escaping () -> Content) {
        self.keyline = keyline
        self.content = content
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 10) { content() }
            .frame(maxWidth: .infinity, alignment: .leading)
            .padding(Brand.cardPadding)
            .background(Brand.bgElev)
            .overlay(alignment: .leading) {
                if let keyline { Rectangle().fill(keyline).frame(width: 3) }
            }
            .clipShape(RoundedRectangle(cornerRadius: Brand.radius))
            .overlay(RoundedRectangle(cornerRadius: Brand.radius).strokeBorder(Brand.border, lineWidth: 1))
    }
}

/// The 11 pt uppercase tracked title a card starts with.
struct CardTitle: View {
    let text: String
    var trailing: String?

    init(_ text: String, trailing: String? = nil) {
        self.text = text
        self.trailing = trailing
    }

    var body: some View {
        HStack {
            Text(text.uppercased()).font(Brand.text(11, weight: .medium, relativeTo: .caption)).tracking(0.6).foregroundStyle(Brand.fgMuted)
            Spacer()
            if let trailing { Text(trailing).font(Brand.text(11, relativeTo: .caption)).foregroundStyle(Brand.fgSubtle) }
        }
    }
}

/// A row that is side by side at ordinary text sizes and one under the other at the accessibility
/// sizes, where a figure has no room beside its label.
struct AdaptiveRow<Content: View>: View {
    var alignment: VerticalAlignment = .center
    var spacing: CGFloat = 8
    /// At the accessibility sizes: wrap like words (pills, short texts) rather than stack.
    var wraps = false
    @ViewBuilder var content: () -> Content
    @Environment(\.dynamicTypeSize) private var size

    var body: some View {
        let layout = !size.isAccessibilitySize ? AnyLayout(HStackLayout(alignment: alignment, spacing: spacing))
            : wraps ? AnyLayout(FlowLayout(spacing: 6)) : AnyLayout(VStackLayout(alignment: .leading, spacing: 4))
        layout { content() }
    }
}

/// A text button inside a card: the accent's colour (or the one given) and a target of at least
/// 44 points each way, whatever its words measure.
struct TapButtonStyle: ButtonStyle {
    var color: Color = Brand.accentText
    @Environment(\.isEnabled) private var enabled

    func makeBody(configuration: Configuration) -> some View {
        configuration.label
            .foregroundStyle(enabled ? color : Brand.fgSubtle)
            .frame(minWidth: 44, minHeight: 44)
            .contentShape(Rectangle())
            .opacity(configuration.isPressed ? 0.5 : 1)
    }
}

extension ButtonStyle where Self == TapButtonStyle {
    static var tap: TapButtonStyle { TapButtonStyle() }
    static func tap(_ color: Color) -> TapButtonStyle { TapButtonStyle(color: color) }
}

enum PillKind {
    case sunken, success, error, warn, info, accent, group, retired, suggest

    var fg: Color {
        switch self {
        case .sunken: Brand.fgMuted
        case .success: Brand.posText
        case .error: Brand.negText
        case .warn: Brand.warnText
        case .info: Brand.infoText
        case .accent, .suggest: Brand.accentText
        case .group: Brand.group
        case .retired: Brand.retired
        }
    }

    var bg: Color {
        switch self {
        case .sunken: Brand.bgSunken
        case .success: Brand.posSoft
        case .error: Brand.negSoft
        case .warn: Brand.warnSoft
        case .info: Brand.infoSoft
        case .accent, .suggest: Brand.accentSoft
        case .group: Brand.group.opacity(0.14)
        case .retired: Brand.retired.opacity(0.16)
        }
    }
}

/// A small rounded label: an account type, a direction, a tag.
struct Pill: View {
    let text: String
    var kind: PillKind = .sunken

    init(_ text: String, _ kind: PillKind = .sunken) {
        self.text = text
        self.kind = kind
    }

    var body: some View {
        Text(text)
            .font(Brand.text(11, weight: .medium, relativeTo: .caption2))
            .foregroundStyle(kind.fg)
            .padding(.horizontal, 6).padding(.vertical, 2)
            .background(kind.bg)
            .clipShape(RoundedRectangle(cornerRadius: 4))
            .overlay {
                if kind == .suggest {
                    RoundedRectangle(cornerRadius: 4).strokeBorder(Brand.accent, style: StrokeStyle(lineWidth: 1, dash: [3, 2]))
                }
            }
            .lineLimit(1)
    }
}

extension Pill {
    /// long is info, short is warn: the web app's reading.
    static func direction(_ d: Direction) -> Pill {
        Pill(d.label, d == .long ? .info : d == .short ? .warn : .sunken)
    }

    static func tag(_ t: JournalTag?) -> Pill? {
        guard let t, t != .unknown else { return nil }
        return Pill(t.rawValue, t == .good ? .success : t == .bad ? .error : .sunken)
    }

    static func accountType(_ a: Account) -> Pill {
        switch a.type {
        case .live: Pill(a.typeLabel, .success)
        case .propFunded: Pill(a.typeLabel, .info)
        case .propLive: Pill(a.typeLabel, .accent)
        case .propEval: Pill(a.typeLabel, .warn)
        case .paper: Pill(a.typeLabel, .sunken)
        default: Pill(a.typeLabel.isEmpty ? "?" : a.typeLabel, .sunken)
        }
    }
}

/// A P&L figure in the mono face, green for gains and zero, red for losses, muted when unknown.
struct PnlChip: View {
    enum Size { case hero, lg, md, sm }
    let value: Double?
    var size: Size = .md
    var solid = false
    var dashed = false

    init(_ value: Double?, size: Size = .md, solid: Bool = false, dashed: Bool = false) {
        self.value = value
        self.size = size
        self.solid = solid
        self.dashed = dashed
    }

    private var points: CGFloat {
        switch size {
        case .hero: 36
        case .lg: 24
        case .md: 16
        case .sm: 13
        }
    }

    var body: some View {
        let color = Brand.pnl(value)
        Text(Formatting.money(value))
            .font(Brand.mono(points, bold: size == .hero || size == .lg))
            .lineLimit(1).minimumScaleFactor(0.5) // a figure shrinks before it loses a digit
            .foregroundStyle(solid ? Color.white : color)
            .padding(.horizontal, solid ? 8 : 0).padding(.vertical, solid ? 2 : 0)
            .background(solid ? color : .clear)
            .clipShape(RoundedRectangle(cornerRadius: 4))
            .overlay {
                if dashed { RoundedRectangle(cornerRadius: 4).strokeBorder(Brand.fgSubtle, style: StrokeStyle(lineWidth: 1, dash: [3, 2])).padding(-3) }
            }
            .accessibilityLabel(value.map { $0 < 0 ? "loss \(Formatting.money($0))" : "gain \(Formatting.money($0))" } ?? "no figure")
    }
}

/// A row of small stats: label above, value below; a list of them at the accessibility text
/// sizes. A colour says something about a figure, so one that is not known has none.
struct StatStrip: View {
    struct Stat: Identifiable {
        var label: String
        var value: String
        var color: Color?
        var id: String { label }

        static func wins(_ n: Int) -> Stat { Stat(label: "wins", value: "\(n)", color: n > 0 ? Brand.posText : nil) }
        static func losses(_ n: Int) -> Stat { Stat(label: "losses", value: "\(n)", color: n > 0 ? Brand.negText : nil) }
    }
    let stats: [Stat]
    @Environment(\.dynamicTypeSize) private var size

    var body: some View {
        if size.isAccessibilitySize {
            VStack(alignment: .leading, spacing: 6) {
                ForEach(stats) { s in
                    HStack(alignment: .firstTextBaseline, spacing: 8) {
                        label(s)
                        Spacer(minLength: 0)
                        value(s)
                    }
                }
            }
        } else {
            HStack(alignment: .top, spacing: 6) {
                ForEach(stats) { s in
                    VStack(alignment: .leading, spacing: 2) {
                        label(s)
                        value(s)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
            }
        }
    }

    private func label(_ s: Stat) -> some View {
        Text(s.label.uppercased()).font(Brand.text(11, weight: .medium, relativeTo: .caption2)).tracking(0.2).foregroundStyle(Brand.fgSubtle)
            .lineLimit(1).minimumScaleFactor(0.7)
    }

    private func value(_ s: Stat) -> some View {
        Text(s.value).font(Brand.mono(14)).foregroundStyle(s.value == Formatting.unknown ? Brand.fgMuted : s.color ?? Brand.fg)
            .lineLimit(1).minimumScaleFactor(0.5)
    }
}

/// A calendar day: the date and the net, tinted by the net against the month's largest. A cell
/// of a grid has no room to grow, so its type keeps one size.
struct HeatCell: View {
    static let height: CGFloat = 56
    let day: Int
    let net: Double?
    let trades: Int
    let scale: Double // the month's largest |net|
    var isToday = false

    private var tint: Color {
        guard let net, scale > 0, net != 0 else { return Brand.bgSunken }
        let step = min(3, Int((abs(net) / scale) * 4))
        return net > 0 ? Brand.heatPos[step] : Brand.heatNeg[step]
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 1) {
            Text("\(day)").font(Brand.text(11, weight: isToday ? .bold : .regular, relativeTo: .caption2)).foregroundStyle(isToday ? Brand.accentText : Brand.fgMuted)
            Spacer(minLength: 0)
            if let net {
                Text(Formatting.moneyShort(net)).font(Brand.fixedMono(11)).foregroundStyle(Brand.pnl(net)).lineLimit(1).minimumScaleFactor(0.7)
                Text("\(trades)").font(Brand.text(11, relativeTo: .caption2)).foregroundStyle(Brand.fgSubtle)
            }
        }
        .padding(4)
        .frame(maxWidth: .infinity, minHeight: Self.height, alignment: .topLeading)
        .dynamicTypeSize(.large)
        .background(tint)
        .clipShape(RoundedRectangle(cornerRadius: 4))
        .overlay(RoundedRectangle(cornerRadius: 4).strokeBorder(isToday ? Brand.accent : Brand.border, lineWidth: 1))
    }
}
