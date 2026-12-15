import FreesideAPI
import SwiftUI

struct TaskRowView: View {
    let task: Components.Schemas.Task
    let position: TaskDisplay.Position?
    var isSelected = false
    var now: Date?
    var showsIdentifier = false
    var sectionRow: TaskDisplay.SectionRow?
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @Environment(\.locale) private var locale
    @Environment(\.timeZone) private var timeZone

    var body: some View {
        Group {
            if let now {
                row(at: now)
            } else {
                TimelineView(.periodic(from: .now, by: 60)) { context in
                    row(at: context.date)
                }
            }
        }
        .contextMenu {
            Button("Copy task name") { Clipboard.copy(task.display_names.task.text) }
        }
    }

    private func row(at now: Date) -> some View {
        let lines = TaskDisplay.rowLines(task, position: position)
        let name = task.display_names.task
        let closing = Closing(
            recorded: TaskDisplay.stopConfirmation(task),
            guidance: lines.visibleGuidance(attention: position?.attention == true))
        let spoken = lines.all.dropFirst().joined(separator: ", ")
        return SidebarRow(
            keyword: .init(
                text: sectionRow?.keyword ?? lines.status,
                color: (sectionRow?.cut ?? TaskDisplay.statusCut(task, position: position)).text,
                marksAgent: name.source == .agent),
            time: .init(
                text: TaskDisplay.rowTime(task, now: now), exact: TaskDisplay.exactActivityTimestamp(task)),
            isSelected: isSelected
        ) {
            EmptyView()
        } title: {
            TaskNameLabel(
                name: name, font: FreesideFont.rowTitle, monoFont: FreesideFont.monoValue,
                lineLimit: dynamicTypeSize.isAccessibilitySize ? nil : 1, truncation: .tail, drawsAgentMark: false)
        } context: {
            contextText(at: now)
                .overlay(alignment: .bottom) {
                    if !closing.isDrawn, !spoken.isEmpty {
                        Color.clear.frame(height: 1)
                            .accessibilityElement(children: .ignore)
                            .accessibilityLabel(spoken)
                    }
                }
        } closing: {
            if closing.isDrawn {
                closingLine(closing)
                    .accessibilityElement(children: .ignore)
                    .accessibilityLabel(spoken)
            }
        }
    }

    private func contextText(at now: Date) -> some View {
        let context = sectionRow?.context ?? TaskDisplay.rowContext(task, position: position)
        let marker = TaskDisplay.lookAlikeMarker(task, now: now, locale: locale, timeZone: timeZone)
        return SidebarRowContext(line: showsIdentifier ? context.followed(by: marker) : context)
    }

    private struct Closing {
        let recorded: String?
        let guidance: TaskDisplay.RowLines.VisibleGuidance?

        var isDrawn: Bool { recorded != nil || guidance != nil }
    }

    private func closingLine(_ closing: Closing) -> some View {
        VStack(alignment: .leading, spacing: SidebarRowSurface.lineGap) {
            if let recorded = closing.recorded { closingText(recorded) }
            switch closing.guidance {
            case .link(let title):
                FreesideLink(title: title, face: FreesideFont.noticeAction)
                    .multilineTextAlignment(.leading)
                    .fixedSize(horizontal: false, vertical: true)
            case .sentence(let sentence): closingText(sentence)
            case nil: EmptyView()
            }
        }
    }

    private func closingText(_ line: String) -> some View {
        Text(line)
            .font(FreesideFont.cardBody)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
    }
}

struct SidebarRowContext: View {
    enum Face {
        case row
        case compact

        var font: Font {
            switch self {
            case .row: FreesideFont.rowContext
            case .compact: FreesideFont.trailingSummary
            }
        }

        var size: CGFloat {
            switch self {
            case .row: FreesideFont.rowContextSize
            case .compact: FreesideFont.trailingSummarySize
            }
        }
    }

    private let line: TaskDisplay.ContextLine
    private let spoken: String?
    private let face: Face
    @ScaledMetric private var size: CGFloat

    init(text: String) {
        self.init(line: .init(project: text, spoken: text), spoken: nil, face: .compact)
    }

    init(line: TaskDisplay.ContextLine, face: Face = .row) {
        self.init(line: line, spoken: line.spoken, face: face)
    }

    private init(line: TaskDisplay.ContextLine, spoken: String?, face: Face) {
        self.line = line
        self.spoken = spoken
        self.face = face
        _size = ScaledMetric(
            wrappedValue: screenshotMetricBase(face.size, relativeTo: .footnote), relativeTo: .footnote)
    }

    private static func keepingSeparators(_ text: String) -> String {
        text.replacingOccurrences(of: " · ", with: "\u{00A0}· ")
    }

    private var text: Text {
        let identity = line.references.reduce(Text(Self.keepingSeparators(line.project))) { drawn, reference in
            Text("\(drawn)  \(ForgeGlyph.text(reference, size: size))\u{2060}\(String(reference.number))")
        }
        return Text("\(identity)\(Self.keepingSeparators(line.markers.map { " · \($0)" }.joined()))")
    }

    var body: some View {
        let drawn =
            text
            .font(face.font)
            .foregroundStyle(Color.inkDim)
            .fixedSize(horizontal: false, vertical: true)
        if let spoken {
            drawn.spokenAs(spoken)
        } else {
            drawn
        }
    }
}

enum ForgeGlyph {
    private static let grid: CGFloat = 16
    private static let capitalHeight: CGFloat = 0.698
    private static let gapBeforeNumber: CGFloat = 0.4

    enum Mark {
        case issue
        case pullRequest
    }

    static func text(_ reference: TaskDisplay.ForgeReference, size: CGFloat) -> Text {
        switch reference {
        case .issue: text(.issue, size: size)
        case .pullRequest: text(.pullRequest, size: size)
        }
    }

    static func text(_ mark: Mark, size: CGFloat) -> Text {
        let image = Image(size: CGSize(width: size * (1 + gapBeforeNumber), height: size)) { context in
            context.scaleBy(x: size / grid, y: size / grid)
            context.stroke(outline(mark), with: .color(.black), style: stroke)
            if case .issue = mark {
                context.fill(circle(x: 8, y: 8, radius: 2), with: .color(.black))
            }
        }
        return Text(image.renderingMode(.template))
            .font(fontTooSmallToStretchTheLine)
            .baselineOffset(size * (capitalHeight - 1) / 2)
    }

    private static let fontTooSmallToStretchTheLine = Font.system(size: 1)
    private static let stroke = StrokeStyle(lineWidth: 1.6, lineCap: .round, lineJoin: .round)

    private static func outline(_ mark: Mark) -> Path {
        switch mark {
        case .issue: circle(x: 8, y: 8, radius: 6.5)
        case .pullRequest: pullRequest
        }
    }

    private static var pullRequest: Path {
        var path = circle(x: 3.5, y: 3.25, radius: 2)
        path.addPath(circle(x: 3.5, y: 12.75, radius: 2))
        path.addPath(circle(x: 12.5, y: 12.75, radius: 2))
        path.move(to: CGPoint(x: 3.5, y: 5.25))
        path.addLine(to: CGPoint(x: 3.5, y: 10.75))
        path.move(to: CGPoint(x: 12.5, y: 10.75))
        path.addLine(to: CGPoint(x: 12.5, y: 5.25))
        path.addQuadCurve(to: CGPoint(x: 10.5, y: 3.25), control: CGPoint(x: 12.5, y: 3.25))
        path.addLine(to: CGPoint(x: 8, y: 3.25))
        path.move(to: CGPoint(x: 10, y: 1.25))
        path.addLine(to: CGPoint(x: 8, y: 3.25))
        path.addLine(to: CGPoint(x: 10, y: 5.25))
        return path
    }

    private static func circle(x: CGFloat, y: CGFloat, radius: CGFloat) -> Path {
        Path(ellipseIn: CGRect(x: x - radius, y: y - radius, width: radius * 2, height: radius * 2))
    }
}

extension View {
    func spokenAs(_ label: String) -> some View {
        accessibilityElement(children: .ignore)
            .accessibilityAddTraits(.isStaticText)
            .accessibilityLabel(label)
    }
}
