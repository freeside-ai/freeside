import FreesideAPI
import SwiftUI
import UniformTypeIdentifiers

#if os(iOS)
    import PhotosUI
#endif

struct NewTaskSheet: View {
    typealias Role = AgentChoiceDisplay.Role

    @Environment(\.dismiss) private var dismiss
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize
    let projects: [String]
    let projectRepositories: [String: String]
    @State private var model: TaskSubmissionModel
    let onSubmitted: (String) -> Void
    var rendersInteractiveControls = true
    var platform = Platform.current

    enum Platform {
        case mac
        case phone

        static var current: Platform {
            #if os(macOS)
                .mac
            #else
                .phone
            #endif
        }
    }

    let draftStore: NewTaskDraftStore
    @State private var sentDraft: NewTaskDraft?
    @State private var hasPinnedProject = false
    @State private var promptBrowse = TaskPromptBrowseState()
    @State private var thumbnails: [String: CGImage]
    @State private var refusals: [String]
    @State private var showsFileImporter = false
    #if os(iOS)
        @State private var showsPhotoPicker = false
        @State private var photoSelection: [PhotosPickerItem] = []
    #endif
    @State private var textHeight: CGFloat = 0
    @State private var openRole: Role?
    #if os(iOS)
        @FocusState private var editorIsFocused: Bool
    #endif
    @State private var isSubmitting = false
    @State private var submitTask: Task<Void, Never>?

    init(
        projects: [String],
        projectRepositories: [String: String] = [:],
        model: TaskSubmissionModel,
        draftStore: NewTaskDraftStore,
        onSubmitted: @escaping (String) -> Void,
        rendersInteractiveControls: Bool = true,
        platform: Platform = .current,
        initialRefusals: [String] = []
    ) {
        self.projects = projects
        self.projectRepositories = projectRepositories
        _model = State(initialValue: model)
        self.draftStore = draftStore
        self.onSubmitted = onSubmitted
        self.rendersInteractiveControls = rendersInteractiveControls
        self.platform = platform
        _thumbnails = State(
            initialValue: draftStore.draft.attachments.items.reduce(into: [:]) { thumbnails, item in
                if item.isImage { thumbnails[item.digest] = ComposerAttachmentIntake.thumbnail(item.bytes) }
            })
        _refusals = State(initialValue: initialRefusals)
    }

    static let sourcePlaceholder = "What should the agent work on?"

    private var shown: NewTaskDraft { sentDraft ?? draftStore.draft }
    private var source: String { shown.source }
    private var choices: [Role: AgentChoiceDisplay.Selection] { shown.choices }
    private var agentsOpen: Bool { shown.agentsOpen }
    private var attachments: TaskAttachmentDraft { shown.attachments }
    private var projectID: String {
        Self.displayedProject(draft: draftStore.draft, sentDraft: sentDraft, in: projects, pinned: hasPinnedProject)
    }

    static func resolvedProject(_ stored: String?, in projects: [String], pinned: Bool = false) -> String {
        if let stored, projects.contains(stored) { return stored }
        if pinned { return "" }
        return projects.first ?? ""
    }

    static func displayedProject(
        draft: NewTaskDraft, sentDraft: NewTaskDraft?, in projects: [String], pinned: Bool
    ) -> String {
        if let sentDraft { return sentDraft.projectID ?? "" }
        return resolvedProject(draft.projectID, in: projects, pinned: pinned)
    }

    static func pinProject(
        in draftStore: NewTaskDraftStore, projects: [String], pinned: inout Bool, hasSentDraft: Bool
    ) {
        guard !pinned, !hasSentDraft, !projects.isEmpty else { return }
        let chosen = resolvedProject(draftStore.draft.projectID, in: projects, pinned: false)
        if !chosen.isEmpty {
            if draftStore.draft.projectID != chosen {
                draftStore.draft.projectID = chosen
            }
            pinned = true
        }
    }

    static func handleProjectChange(
        in draftStore: NewTaskDraftStore, browse: TaskPromptBrowseState, hasSentDraft: Bool
    ) {
        guard !hasSentDraft, let typed = browse.end() else { return }
        draftStore.draft.source = typed
    }

    private var sourceBinding: Binding<String> {
        Binding(get: { shown.source }, set: { draftStore.draft.source = $0 })
    }

    private var projectBinding: Binding<String> {
        Binding(
            get: { projectID },
            set: {
                draftStore.draft.projectID = $0
                hasPinnedProject = true
            })
    }

    static func settles(_ state: TaskSubmissionModel.SubmissionState, taskID: String?) -> Bool {
        if taskID != nil { return true }
        switch state {
        case .lost, .submitted: return true
        case .idle, .submitting, .rejected: return false
        }
    }

    static func detach(_ draftStore: NewTaskDraftStore, browse: TaskPromptBrowseState) -> NewTaskDraft {
        browse.edited()
        let sent = draftStore.draft
        draftStore.clear()
        return sent
    }

    @discardableResult
    static func settle(
        _ draftStore: NewTaskDraftStore, sent: NewTaskDraft, after state: TaskSubmissionModel.SubmissionState,
        taskID: String?
    ) -> Bool {
        guard settles(state, taskID: taskID) else {
            draftStore.restore(sent)
            return false
        }
        return true
    }

    static func close(_ draftStore: NewTaskDraftStore, browse: TaskPromptBrowseState, submitted: Bool) {
        guard let typed = browse.end(), !submitted else { return }
        draftStore.draft.source = typed
    }

    static func canDiscard(_ draft: NewTaskDraft, isFrozen: Bool) -> Bool {
        !draft.isEmpty && !isFrozen
    }

    static let droppedAttachmentsSentence = "Attachments didn't survive the relaunch. Add them again."

    enum FieldDisplay: Equatable {
        case placeholder(String)
        case value(String)
    }

    static func fieldDisplay(_ draft: String, placeholder: String) -> FieldDisplay {
        draft.isEmpty ? .placeholder(placeholder) : .value(draft)
    }

    struct Submission: Equatable {
        let source: String
    }

    static func submission(source: String) -> Submission {
        Submission(source: source.trimmingCharacters(in: .whitespacesAndNewlines))
    }

    static func send(
        _ submission: Submission, projectID: String, choices: [Role: AgentChoiceDisplay.Selection],
        attachments: TaskAttachmentDraft = TaskAttachmentDraft(), through model: TaskSubmissionModel
    ) async -> String? {
        await model.submit(
            projectID: projectID, source: submission.source,
            taskLines: AgentChoiceDisplay.taskLines(choices: choices), attachments: attachments)
    }

    static let macTextCap: CGFloat = 0.6 * 600
    static let phoneTextShare: CGFloat = 0.6

    private var isLost: Bool {
        if case .lost = model.state { return true }
        return false
    }

    private var isFrozen: Bool { isLost || isSubmitting }

    private var canSubmit: Bool {
        !Self.submission(source: source).source.isEmpty && !projectID.isEmpty && projects.contains(projectID)
            && !isSubmitting && !isLost
            && TaskSubmissionModel.canCompose(freshness: model.freshness)
            && missingChoices.isEmpty
    }

    private var missingChoices: [AgentChoiceDisplay.MissingChoice] {
        AgentChoiceDisplay.missingChoices(choices: choices, catalog: model.agentCatalog)
    }

    var body: some View {
        sheet
            .freesideSheetPresentation()
            .onDisappear {
                submitTask?.cancel()
                Self.close(draftStore, browse: promptBrowse, submitted: sentDraft != nil)
            }
            .onAppear {
                Self.pinProject(
                    in: draftStore, projects: projects, pinned: &hasPinnedProject, hasSentDraft: sentDraft != nil)
            }
            .onChange(of: projects) {
                Self.pinProject(
                    in: draftStore, projects: projects, pinned: &hasPinnedProject, hasSentDraft: sentDraft != nil)
            }
            .onChange(of: projectID) {
                Self.handleProjectChange(in: draftStore, browse: promptBrowse, hasSentDraft: sentDraft != nil)
            }
            .modifier(AttachmentPickers(sheet: self))
    }

    @ViewBuilder private var sheet: some View {
        if rendersInteractiveControls {
            #if os(iOS)
                NavigationStack {
                    GeometryReader { proxy in
                        ScrollView {
                            composer(textCap: Self.phoneTextShare * proxy.size.height)
                                .padding(.horizontal, 12)
                                .padding(.vertical, 8)
                        }
                    }
                    .background(Color.ground)
                    .navigationTitle("New Task")
                    .navigationBarTitleDisplayMode(.inline)
                    .toolbar {
                        ToolbarItem(placement: .cancellationAction) {
                            Button("Cancel") { dismiss() }
                        }
                        ToolbarItem(placement: .topBarLeading) {
                            Button("Discard", role: .destructive) { discard() }
                                .disabled(!Self.canDiscard(draftStore.draft, isFrozen: isFrozen))
                        }
                        ToolbarItem(placement: .confirmationAction) {
                            Button("Submit") { performSubmit() }
                                .fontWeight(.semibold)
                                .disabled(!canSubmit)
                        }
                    }
                }
            #else
                composer(textCap: Self.macTextCap)
                    .padding(12)
                    .frame(minWidth: 380, idealWidth: 560, alignment: .top)
                    .background(Color.ground)
                    .background(
                        Button("", action: { dismiss() })
                            .buttonStyle(.plain)
                            .keyboardShortcut(.cancelAction)
                            .frame(width: 0, height: 0)
                            .opacity(0)
                            .accessibilityHidden(true)
                    )
            #endif
        } else {
            composer(textCap: Self.macTextCap)
                .padding(12)
                .frame(maxWidth: .infinity, alignment: .top)
                .background(Color.ground)
        }
    }

    private func composer(textCap: CGFloat) -> some View {
        VStack(alignment: .leading, spacing: 10) {
            VStack(alignment: .leading, spacing: 0) {
                Group {
                    textArea(cap: textCap)
                    if !attachments.isEmpty { attachmentChips }
                    if agentsOpen { roleList }
                    missingAgentNotice
                    refusalNotice
                    foot
                }
                .disabled(isFrozen)
            }
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color.ground2, in: RoundedRectangle(cornerRadius: 12))
            .clipShape(RoundedRectangle(cornerRadius: 12))
            .overlay(RoundedRectangle(cornerRadius: 12).strokeBorder(Color.itemBorder))
            .onDrop(of: [.fileURL, .image], isTargeted: nil) { providers in
                guard rendersInteractiveControls, !isFrozen else { return false }
                let (repository, held) = (projectRepositories[projectID], attachments.usage)
                attach {
                    await ComposerAttachmentIntake.items(
                        from: providers, origin: .pasted, repository: repository, held: held)
                }
                return true
            }
            status
            draftNotices
        }
    }

    private static var fourLines: some View {
        Text("A\nA\nA\nA").font(FreesideFont.statement)
    }

    @ViewBuilder private func textArea(cap: CGFloat) -> some View {
        if rendersInteractiveControls {
            sourceEditor(cap: cap)
                .overlay(alignment: .topLeading) {
                    if case .placeholder(let placeholder) = Self.fieldDisplay(
                        source, placeholder: Self.sourcePlaceholder)
                    {
                        Text(placeholder)
                            .font(FreesideFont.statement)
                            .foregroundStyle(Color.inkDim)
                            .padding(Self.editorTextInsets)
                            .allowsHitTesting(false)
                            .accessibilityHidden(true)
                    }
                }
                .padding(.vertical, 14 - Self.editorTextInsets.top)
                .padding(.horizontal, 16 - Self.editorTextInsets.leading)
        } else {
            ZStack(alignment: .topLeading) {
                Self.fourLines.hidden()
                staticFieldText(source, placeholder: Self.sourcePlaceholder)
                    .fixedSize(horizontal: false, vertical: true)
            }
            .frame(maxWidth: .infinity, maxHeight: cap, alignment: .topLeading)
            .clipped()
            .padding(.vertical, 14)
            .padding(.horizontal, 16)
        }
    }

    private func staticFieldText(_ draft: String, placeholder: String) -> some View {
        let display = Self.fieldDisplay(draft, placeholder: placeholder)
        return Group {
            switch display {
            case .placeholder(let text): Text(text).foregroundStyle(Color.inkDim)
            case .value(let text): Text(text).foregroundStyle(Color.ink)
            }
        }
        .font(FreesideFont.statement)
    }

    #if os(iOS)
        private static let editorTextInsets = EdgeInsets(top: 8, leading: 5, bottom: 8, trailing: 5)
    #else
        private static let editorTextInsets = EdgeInsets(top: 0, leading: 5, bottom: 0, trailing: 5)
    #endif

    @ViewBuilder private func sourceEditor(cap: CGFloat) -> some View {
        #if os(macOS)
            TaskPromptEditor(
                text: sourceBinding, history: model.promptHistory.prompts(for: projectID), browse: promptBrowse,
                onSubmit: performSubmit, contentHeight: $textHeight, onAttach: attach(pasted:)
            )
            .frame(height: min(max(textHeight, TaskPromptEditor.height(lines: 4)), cap))
        #else
            ZStack(alignment: .topLeading) {
                Self.fourLines
                Text(source.hasSuffix("\n") ? source + " " : source)
                    .font(FreesideFont.statement)
            }
            .padding(Self.editorTextInsets)
            .hidden()
            .frame(maxWidth: .infinity, maxHeight: cap, alignment: .topLeading)
            .overlay {
                TextEditor(text: sourceBinding)
                    .font(FreesideFont.statement)
                    .focused($editorIsFocused)
                    .scrollContentBackground(.hidden)
                    .accessibilityLabel("Work to do")
                    .accessibilityAction(named: "Submit") { performSubmit() }
            }
        #endif
    }

    static let noTreeText = "The daemon has no agent tree, so it picks every agent."

    @ViewBuilder private var roleList: some View {
        switch platform {
        case .mac:
            roleChips
        case .phone:
            ViewThatFits(in: .horizontal) {
                WidestItemWrappingHStack {
                    ForEach(AgentChoiceDisplay.roleOrder, id: \.self) { role in
                        roleControl(role, style: .chip)
                    }
                }
                roleRows
            }
            .padding(.horizontal, 10)
            .padding(.bottom, 8)
            .frame(maxWidth: .infinity, alignment: .leading)
            .rolePickerPresentation(
                item: Binding(
                    get: { openRole.map(OpenRolePicker.init) },
                    set: { openRole = $0?.role })
            ) { opened in
                rolePickerView(opened.role)
            }
        }
    }

    private var roleChips: some View {
        WrappingHStack(horizontalSpacing: 6, verticalSpacing: 6) {
            ForEach(AgentChoiceDisplay.roleOrder, id: \.self) { role in
                roleControl(role, style: .chip)
            }
        }
        .padding(.horizontal, 10)
        .padding(.bottom, 8)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var roleRows: some View {
        VStack(spacing: 0) {
            ForEach(AgentChoiceDisplay.roleOrder, id: \.self) { role in
                if role != AgentChoiceDisplay.roleOrder.first {
                    Rectangle()
                        .fill(Color.rule)
                        .frame(height: 1)
                        .padding(.horizontal, 10)
                        .accessibilityHidden(true)
                }
                roleControl(role, style: .row)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .background(Color.ground2)
        .clipShape(RoundedRectangle(cornerRadius: 8))
        .overlay(RoundedRectangle(cornerRadius: 8).strokeBorder(Color.secondaryBorder, lineWidth: 1))
    }

    private enum RoleLabelStyle {
        case chip
        case row
    }

    private struct OpenRolePicker: Identifiable {
        let role: Role
        var id: Role { role }
    }

    @ViewBuilder private func roleLabel(_ role: Role, style: RoleLabelStyle) -> some View {
        let title = AgentChoiceDisplay.title(for: role)
        let catalog = model.agentCatalog
        let chosen = choices[role]
        switch style {
        case .chip:
            RoleChip(
                role: title, value: chosen.map { AgentChoiceDisplay.choiceLabel($0, roles: [role], catalog: catalog) },
                defaultValue: AgentChoiceDisplay.defaultSettingsLabel(
                    role: role, policy: model.routingPolicy, catalog: catalog),
                isActive: openRole == role)
        case .row:
            RoleRow(
                role: title,
                value: chosen.map { AgentChoiceDisplay.choiceLines($0, roles: [role], catalog: catalog).lines },
                defaultValue: AgentChoiceDisplay.defaultSettingsLines(
                    role: role, policy: model.routingPolicy, catalog: catalog)?.lines,
                isActive: openRole == role)
        }
    }

    @ViewBuilder private func roleControl(_ role: Role, style: RoleLabelStyle) -> some View {
        if rendersInteractiveControls {
            let title = AgentChoiceDisplay.title(for: role)
            let catalog = model.agentCatalog
            let chosenLabel = choices[role].map { AgentChoiceDisplay.choiceLabel($0, roles: [role], catalog: catalog) }
            let defaultLabel = AgentChoiceDisplay.defaultLabel(
                role: role, policy: model.routingPolicy, catalog: catalog)
            let button = Button {
                #if os(iOS)
                    editorIsFocused = false
                #endif
                openRole = role
            } label: {
                roleLabel(role, style: style)
            }
            .buttonStyle(.plain)
            .accessibilityLabel("\(title) agent")
            .accessibilityValue(chosenLabel ?? defaultLabel)
            .accessibilityHint("Opens the \(title.lowercased())'s agent picker")
            switch platform {
            case .mac:
                button.rolePickerPresentation(
                    isPresented: Binding(
                        get: { openRole == role },
                        set: { isPresented in if !isPresented, openRole == role { openRole = nil } })
                ) {
                    rolePickerView(role)
                }
            case .phone:
                button
            }
        } else {
            roleLabel(role, style: style)
        }
    }

    private func rolePickerView(_ role: Role) -> some View {
        RolePickerView(
            picker: Self.rolePicker(role, choices: choices, model: model), catalog: model.agentCatalog,
            policy: model.routingPolicy, pools: model.usagePools,
            onConfirm: { selection in
                draftStore.draft.choices[role] = selection
                openRole = nil
            },
            onCancel: { openRole = nil })
    }

    static func rolePicker(
        _ role: Role, choices: [Role: AgentChoiceDisplay.Selection], model: TaskSubmissionModel
    ) -> RolePicker {
        .draft(role: role, chosen: choices[role], catalog: model.agentCatalog)
    }

    @ViewBuilder private var missingAgentNotice: some View {
        if !missingChoices.isEmpty {
            VStack(alignment: .leading, spacing: 4) {
                ForEach(missingChoices, id: \.selection) { missing in
                    Text(missing.sentence)
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.waxText)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .padding(.horizontal, 12)
            .padding(.bottom, 8)
        }
    }

    private var attachmentChips: some View {
        WrappingHStack(horizontalSpacing: 6, verticalSpacing: 6) {
            ForEach(attachments.chips) { chip in
                switch chip {
                case .file(_, let item):
                    ComposerAttachmentChip(attachment: item, thumbnail: thumbnails[item.digest]) {
                        remove(item)
                    }
                case .folder(let name, let items):
                    ComposerFolderChip(
                        name: name, fileCount: items.count, totalBytes: items.reduce(0) { $0 + $1.sizeBytes }
                    ) {
                        removeFolder(name)
                    }
                }
            }
        }
        .padding(.horizontal, 10)
        .padding(.bottom, 8)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder private var refusalNotice: some View {
        if !refusals.isEmpty {
            VStack(alignment: .leading, spacing: 4) {
                ForEach(Array(refusals.enumerated()), id: \.offset) { _, refusal in
                    Text(refusal)
                        .font(FreesideFont.cardBody)
                        .foregroundStyle(Color.waxText)
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
            .padding(.horizontal, 12)
            .padding(.bottom, 8)
            .accessibilityElement(children: .combine)
        }
    }

    @ViewBuilder private var attachChip: some View {
        let chip = ComposerChip(glyph: "+", text: "Attach")
        if rendersInteractiveControls {
            #if os(iOS)
                Menu {
                    Button("Photos", systemImage: "photo.on.rectangle") { showsPhotoPicker = true }
                    Button("Files", systemImage: "folder") { showsFileImporter = true }
                    PasteButton(supportedContentTypes: [.image, .fileURL]) { providers in
                        let held = attachments.usage
                        attach {
                            await ComposerAttachmentIntake.items(
                                from: providers, origin: .pasted, repository: nil, held: held)
                        }
                    }
                } label: {
                    chip
                }
                .menuStyle(.button)
                .buttonStyle(.plain)
                .menuIndicator(.hidden)
                .accessibilityLabel("Attach")
            #else
                Button {
                    showsFileImporter = true
                } label: {
                    chip
                }
                .buttonStyle(.plain)
                .help("Attach files or folders. You can also drop or paste them.")
                .accessibilityLabel("Attach files or folders")
            #endif
        } else {
            chip
        }
    }

    private func attach(_ load: @escaping @Sendable () async -> [ComposerAttachmentIntake.Item]) {
        guard !isFrozen else { return }
        Task {
            let items = await load()
            guard !isFrozen else { return }
            var batchRefusals: [String] = []
            for item in items {
                switch item {
                case .refused(let sentence):
                    batchRefusals.append(sentence)
                case .attachment(let name, let claim, let bytes):
                    switch draftStore.draft.attachments.add(name: name, claimedMediaType: claim, bytes: bytes) {
                    case .added(let added):
                        if added.isImage, thumbnails[added.digest] == nil {
                            thumbnails[added.digest] = ComposerAttachmentIntake.thumbnail(bytes)
                        }
                    case .refused(let sentence):
                        batchRefusals.append(sentence)
                    }
                case .folder(let name, let files, let links):
                    switch draftStore.draft.attachments.addFolder(name: name, files: files) {
                    case .added(let folder, _):
                        if let sentence = ComposerAttachmentIntake.skippedLinksSentence(folder: folder, links: links) {
                            batchRefusals.append(sentence)
                        }
                    case .refused(let sentence):
                        batchRefusals.append(sentence)
                    }
                case .repositoryPath(let path):
                    draftStore.draft.source = Self.appendingPath(path, to: draftStore.draft.source)
                }
            }
            refusals = batchRefusals
        }
    }

    static func appendingPath(_ path: String, to draft: String) -> String {
        guard let last = draft.last, !last.isWhitespace else { return draft + path }
        return draft + " " + path
    }

    private func attach(files urls: [URL]) {
        let (repository, held) = (projectRepositories[projectID], attachments.usage)
        attach {
            await Task.detached {
                ComposerAttachmentIntake.files(at: urls, repository: repository, held: held)
            }.value
        }
    }

    private func attach(pasted: ComposerAttachmentIntake.Pasted) {
        switch pasted {
        case .files(let urls):
            attach(files: urls)
        case .image(let data):
            attach { [ComposerAttachmentIntake.image(data, origin: .pasted)] }
        }
    }

    private func remove(_ item: DraftAttachment) {
        draftStore.draft.attachments.remove(name: item.name)
        dropUnheldThumbnails()
    }

    private func removeFolder(_ name: String) {
        draftStore.draft.attachments.removeFolder(name: name)
        dropUnheldThumbnails()
    }

    private func dropUnheldThumbnails() {
        let held = Set(attachments.items.map(\.digest))
        thumbnails = thumbnails.filter { held.contains($0.key) }
    }

    private struct AttachmentPickers: ViewModifier {
        let sheet: NewTaskSheet

        #if os(macOS)
            static let pickableTypes: [UTType] = [.data, .folder]
        #else
            static let pickableTypes: [UTType] = [.data]
        #endif

        func body(content: Content) -> some View {
            if sheet.rendersInteractiveControls {
                content
                    .fileImporter(
                        isPresented: sheet.$showsFileImporter, allowedContentTypes: Self.pickableTypes,
                        allowsMultipleSelection: true
                    ) { result in
                        if case .success(let urls) = result { sheet.attach(files: urls) }
                    }
                    #if os(iOS)
                        .photosPicker(
                            isPresented: sheet.$showsPhotoPicker, selection: sheet.$photoSelection,
                            matching: .images
                        )
                        .onChange(of: sheet.photoSelection) {
                            let picked = sheet.photoSelection
                            guard !picked.isEmpty else { return }
                            sheet.photoSelection = []
                            sheet.attach {
                                var items: [ComposerAttachmentIntake.Item] = []
                                for item in picked {
                                    if let data = try? await item.loadTransferable(type: Data.self) {
                                        items.append(ComposerAttachmentIntake.image(data, origin: .photo))
                                    } else {
                                        items.append(.refused("A photo couldn't be loaded."))
                                    }
                                }
                                return items
                            }
                        }
                    #endif
            } else {
                content
            }
        }
    }

    private var foot: some View {
        Group {
            switch platform {
            case .mac:
                macFoot
            case .phone:
                WrappingHStack(horizontalSpacing: 6, verticalSpacing: 6) {
                    projectChip
                    agentsChip
                    attachChip
                }
            }
        }
        .padding(.top, 8)
        .padding(.horizontal, 10)
        .padding(.bottom, 10)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    private var macFoot: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack(alignment: .top, spacing: 6) {
                WrappingHStack(horizontalSpacing: 6, verticalSpacing: 6) {
                    projectChip
                    agentsChip
                }
                #if os(macOS)
                    if rendersInteractiveControls {
                        Spacer(minLength: 0)
                        Button("Discard") { discard() }
                            .buttonStyle(.plain)
                            .font(FreesideFont.cardBody)
                            .foregroundStyle(Color.inkDim)
                            .padding(.vertical, 4)
                            .disabled(!Self.canDiscard(draftStore.draft, isFrozen: isFrozen))
                            .help("Discard this draft")
                    }
                #endif
            }
            ViewThatFits(in: .horizontal) {
                HStack(spacing: 6) {
                    attachChip
                    Spacer(minLength: 0)
                    KeyHints(stacked: false)
                }
                HStack(alignment: .top, spacing: 6) {
                    attachChip
                    Spacer(minLength: 0)
                    KeyHints(stacked: true)
                }
                VStack(alignment: .trailing, spacing: 6) {
                    attachChip
                        .frame(maxWidth: .infinity, alignment: .leading)
                    ViewThatFits(in: .horizontal) {
                        KeyHints(stacked: false)
                        KeyHints(stacked: true)
                    }
                }
            }
        }
    }

    @ViewBuilder private var projectChip: some View {
        let chip = ComposerChip(glyph: "▣", text: projectLabel)
        if rendersInteractiveControls {
            Menu {
                Picker("Project", selection: projectBinding) {
                    ForEach(projects, id: \.self) { project in
                        Text(project).tag(project)
                    }
                }
                .pickerStyle(.inline)
            } label: {
                chip
            }
            .menuStyle(.button)
            .buttonStyle(.plain)
            .menuIndicator(.hidden)
            .accessibilityLabel("Project")
            .accessibilityValue(projectLabel)
        } else {
            chip
        }
    }

    private var projectLabel: String {
        projectID.isEmpty ? "No project" : projectID
    }

    @ViewBuilder private var agentsChip: some View {
        let summary =
            AgentChoiceDisplay.summary(AgentChoiceDisplay.taskLines(choices: choices), catalog: model.agentCatalog)
            ?? "Default agents"
        let unavailable = model.agentCatalog?.lineup_revision == nil && choices.isEmpty && !agentsOpen
        let chip = ComposerChip(glyph: "◆", text: agentsOpen ? "Agents" : summary, isOpen: agentsOpen)
            .lineLimit(dynamicTypeSize.isAccessibilitySize ? nil : 1)
        if rendersInteractiveControls {
            Button {
                draftStore.draft.agentsOpen.toggle()
            } label: {
                chip
            }
            .buttonStyle(.plain)
            .disabled(unavailable)
            .help(unavailable ? Self.noTreeText : summary)
            .accessibilityLabel("Agents")
            .accessibilityValue(summary)
            .accessibilityHint(unavailable ? Self.noTreeText : "")
        } else {
            chip.disabled(unavailable)
        }
    }

    @ViewBuilder private var status: some View {
        switch model.state {
        case .lost:
            Notice(
                tone: .accent, keyword: "Unconfirmed",
                sentence: Self.unconfirmedSentence
            )
            .accessibilityElement(children: .combine)
        case .rejected(let reason):
            Notice(tone: .wax, keyword: "Failed", sentence: reason)
                .accessibilityElement(children: .combine)
        case .idle, .submitting, .submitted:
            EmptyView()
        }
    }

    @ViewBuilder private var draftNotices: some View {
        if draftStore.attachmentsDroppedAtRelaunch, sentDraft == nil {
            Text(Self.droppedAttachmentsSentence)
                .font(FreesideFont.cardBody)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
        }
        if let warning = draftStore.saveWarning {
            Notice(tone: .wax, keyword: "Not saved", sentence: warning)
                .accessibilityElement(children: .combine)
        }
    }

    private func discard() {
        draftStore.clear()
        dismiss()
    }

    static let unconfirmedSentence =
        "Freeside couldn't confirm this request. It's saved in Unconfirmed submissions in Tasks."

    @discardableResult private func performSubmit() -> Bool {
        guard canSubmit else { return false }
        isSubmitting = true
        let projectID = projectID
        var sent = Self.detach(draftStore, browse: promptBrowse)
        sent.projectID = projectID
        sentDraft = sent
        submitTask = Task {
            let taskID = await Self.send(
                Self.submission(source: sent.source), projectID: projectID, choices: sent.choices,
                attachments: sent.attachments, through: model)
            isSubmitting = false
            if !Self.settle(draftStore, sent: sent, after: model.state, taskID: taskID) { sentDraft = nil }
            guard !Task.isCancelled else { return }
            if let taskID {
                onSubmitted(taskID)
                dismiss()
            }
        }
        return true
    }
}

private struct KeyHints: View {
    let stacked: Bool

    var body: some View {
        let layout =
            stacked
            ? AnyLayout(VStackLayout(alignment: .trailing, spacing: 4))
            : AnyLayout(HStackLayout(spacing: 16))
        layout {
            hint(keys: ["return"], label: "Submit")
            hint(keys: ["shift", "return"], label: "New line")
        }
        .fixedSize()
        .accessibilityHidden(true)
    }

    private func hint(keys: [String], label: String) -> some View {
        HStack(spacing: 5) {
            ForEach(keys, id: \.self) { KeyCap(symbol: $0) }
            Text(label)
                .font(FreesideFont.monoValue)
                .foregroundStyle(Color.inkDim)
        }
    }
}

private struct KeyCap: View {
    let symbol: String

    var body: some View {
        Image(systemName: symbol)
            .font(FreesideFont.monoValue)
            .foregroundStyle(Color.inkDim)
            .padding(.horizontal, 5)
            .padding(.vertical, 2)
            .overlay(RoundedRectangle(cornerRadius: 4).strokeBorder(Color.secondaryBorder, lineWidth: 1))
    }
}
