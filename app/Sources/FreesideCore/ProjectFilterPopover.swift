import SwiftUI

struct ProjectFilterPopover: View {
    static func monogram(_ project: String) -> String {
        let word = project.split(whereSeparator: { "/-_ ".contains($0) }).last.map(String.init) ?? project
        return word.prefix(2).uppercased()
    }

    let projects: [String]
    let offersNoProject: Bool
    let selection: String?
    let onCancel: () -> Void
    let onSelect: (String?) -> Void
    var rendersInteractiveControls = true
    @State private var query = ""
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    @FocusState private var searchFocused: Bool
    @ScaledMetric(relativeTo: .body) private var searchGlyphSize: CGFloat = screenshotMetricBase(
        13, relativeTo: .body)

    private var matches: [String] {
        query.isEmpty ? projects : projects.filter { $0.localizedCaseInsensitiveContains(query) }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text("Projects")
                .font(FreesideFont.readerQuestion)
                .foregroundStyle(Color.ink)
                .accessibilityAddTraits(.isHeader)
                .padding(.bottom, 10)
            HStack(spacing: 8) {
                Image(systemName: "magnifyingglass")
                    .font(.system(size: searchGlyphSize, weight: .medium))
                    .foregroundStyle(Color.inkDim)
                    .accessibilityHidden(true)
                Group {
                    if rendersInteractiveControls {
                        TextField("Search projects…", text: $query)
                            .textFieldStyle(.plain)
                            .focused($searchFocused)
                    } else {
                        Text("Search projects…").foregroundStyle(Color.inkDim)
                    }
                }
                .font(FreesideFont.readerContext)
                .frame(maxWidth: .infinity, alignment: .leading)
            }
            .padding(.horizontal, 10)
            .frame(minHeight: max(32, ReaderRowSurface.controlHeight))
            .background(Color.ground2, in: RoundedRectangle(cornerRadius: 6))
            .overlay {
                if searchFocused {
                    RoundedRectangle(cornerRadius: 6).strokeBorder(Color.accentBorder, lineWidth: 1)
                }
            }
            .padding(.bottom, 8)
            row(title: "All Projects", value: nil)
            ForEach(matches, id: \.self) { project in
                row(title: project, value: project, monogram: Self.monogram(project))
            }
            if matches.isEmpty, !query.isEmpty {
                Text("No projects match “\(query)”.")
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
                    .padding(.vertical, 8)
            }
            if offersNoProject, query.isEmpty {
                row(title: "No Project", value: UnifiedList.noProject)
            }
            ReaderRule()
                .padding(.vertical, 10)
            Button(action: onCancel) {
                Text("Cancel").frame(maxWidth: .infinity)
            }
            .buttonStyle(FreesideActionButtonStyle(tone: .secondary))
            .keyboardShortcut(.cancelAction)
        }
        .padding(14)
        .frame(width: 268)
        .background(Color.ground)
        .readerTreatment()
        .onAppear { searchFocused = true }
    }

    private func row(title: String, value: String?, monogram: String? = nil) -> some View {
        let isSelected = selection == value
        return Button {
            onSelect(value)
        } label: {
            HStack(spacing: 8) {
                if let monogram {
                    Text(monogram)
                        .font(FreesideFont.trailingSummary)
                        .foregroundStyle(Color.inkDim)
                        .frame(minWidth: 22, minHeight: 22)
                        .background(Color.ground3, in: RoundedRectangle(cornerRadius: 5))
                        .accessibilityHidden(true)
                }
                Text(title)
                    .font(FreesideFont.readerHeading)
                    .foregroundStyle(Color.ink)
                    .lineLimit(dynamicTypeSize.isAccessibilitySize ? nil : 1)
                    .truncationMode(.middle)
                    .multilineTextAlignment(.leading)
                Spacer(minLength: 0)
                if isSelected {
                    Image(systemName: "checkmark")
                        .font(FreesideFont.readerHeading)
                        .foregroundStyle(Color.accentText)
                        .accessibilityHidden(true)
                }
            }
            .frame(minHeight: max(32, ReaderRowSurface.controlHeight))
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4)
        .help(title)
        .accessibilityLabel(title)
        .accessibilityAddTraits(isSelected ? .isSelected : [])
    }
}
