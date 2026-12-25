// A note as the app shows it: the blocks of Shared/Markdown.swift in SwiftUI.
import SwiftUI

/// A line of markdown blocks.
struct MarkdownView: View {
    let source: String
    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            ForEach(Array(Markdown.blocks(source).enumerated()), id: \.offset) { _, block in
                blockView(block)
            }
        }
    }

    @ViewBuilder
    private func blockView(_ b: Markdown.Block) -> some View {
        switch b {
        case .heading(let level, let text):
            inline(text).font(Brand.text(level <= 2 ? 17 : 15, weight: .semibold, relativeTo: level <= 2 ? .title3 : .headline)).padding(.top, 4)
        case .paragraph(let text):
            inline(text).font(Brand.text(15, relativeTo: .body))
        case .listItem(let text, let ordered, let indent):
            HStack(alignment: .firstTextBaseline, spacing: 6) {
                Text(ordered ? "·" : "•").foregroundStyle(Brand.fgMuted)
                inline(text).font(Brand.text(15, relativeTo: .body))
            }
            .padding(.leading, CGFloat(indent) * 14)
        case .code(let code):
            Text(code).font(Brand.mono(12)).padding(8).frame(maxWidth: .infinity, alignment: .leading).background(Brand.bgSunken).clipShape(RoundedRectangle(cornerRadius: 4))
        case .rule:
            Rectangle().fill(Brand.border).frame(height: 1).padding(.vertical, 4)
        case .image(let alt, let href):
            AuthImage(href: href, label: alt.isEmpty ? "Image in the note" : alt)
        case .noteMarker(let text):
            Text(text).font(Brand.text(12, relativeTo: .caption)).italic().foregroundStyle(Brand.fgMuted)
        case .quote(let text):
            HStack(spacing: 8) {
                Rectangle().fill(Brand.borderStrong).frame(width: 2)
                inline(text).font(Brand.text(15, relativeTo: .body)).foregroundStyle(Brand.fgMuted)
            }
        case .table(let header, let rows):
            // Cells wrap to the width at hand (a sideways scroll would hide half the table on a phone).
            Grid(alignment: .topLeading, horizontalSpacing: 12, verticalSpacing: 6) {
                GridRow {
                    ForEach(Array(header.enumerated()), id: \.offset) { _, h in
                        inline(h).font(Brand.text(11, weight: .medium, relativeTo: .caption)).foregroundStyle(Brand.fgMuted).textCase(.uppercase)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
                Divider().gridCellUnsizedAxes(.horizontal)
                ForEach(Array(rows.enumerated()), id: \.offset) { _, row in
                    GridRow {
                        ForEach(Array(row.enumerated()), id: \.offset) { _, c in
                            inline(c).font(Brand.text(13, relativeTo: .footnote)).monospacedDigit()
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                }
            }
            .padding(8)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Brand.bgSunken)
            .clipShape(RoundedRectangle(cornerRadius: 4))
        }
    }

    private func inline(_ s: String) -> Text {
        guard var a = try? AttributedString(markdown: s, options: .init(interpretedSyntax: .inlineOnlyPreservingWhitespace)) else {
            return Text(s)
        }
        // The bundled Inter has no italic face, so emphasis alone would vanish: it reads muted too.
        for run in a.runs where run.inlinePresentationIntent?.contains(.emphasized) == true {
            a[run.range].foregroundColor = Brand.fgMuted
        }
        return Text(a)
    }
}
