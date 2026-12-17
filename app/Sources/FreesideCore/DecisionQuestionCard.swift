import FreesideAPI
import SwiftUI

extension DecisionDetailView {
    func questionCard(
        _ modules: CardModules,
        stackedLayout: Bool,
        actionRegionFrameChanged: ((CGRect) -> Void)?
    ) -> some View {
        let item = modules.item
        let foot = cardFoot(modules)
        let leadModules = modules.composition.leadModules
        let questionStart = modules.composition.modules.firstIndex(of: .agentQuestion) ?? leadModules.lowerBound
        return VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
            banner(item)
            if let stale = DecisionCardComposition.staleNotice(for: item) {
                Notice(tone: .wax, keyword: "Stale", sentence: stale)
            }
            if let scope = AgentQuestionPresentation(item)?.scopeConflict {
                scopeConflictCallout(scope)
            }
            cardThread(item, rendersInteractiveControls: modules.register.rendersInteractiveControls)
            VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                questionHeading(modules, foot: foot)
                if foot.folds.aboveActions.contains(.evidence), evidenceExpanded.wrappedValue {
                    questionEvidence(modules, claims: foot.evidenceClaims)
                }
                if let lead = ConclusionDisplay.leadSentence(item) {
                    Text(lead)
                        .font(FreesideFont.readerChoice)
                        .foregroundStyle(Color.ink)
                        .fixedSize(horizontal: false, vertical: true)
                }
                if DecisionCardComposition.rendersAsk(for: item) {
                    untypedQuestion(modules)
                }
                cardModules(questionStart..<questionStart + 1, modules)
            }
            cardModules(questionStart + 1..<leadModules.upperBound, modules)
            outcome(
                item, rendersInteractiveControls: modules.register.rendersInteractiveControls,
                onPage: modules.onPage)
            cardModules(leadModules.lowerBound..<questionStart, modules)
            controlGroup(
                modules,
                stackedLayout: stackedLayout,
                actionRegionFrameChanged: actionRegionFrameChanged)
            hairlineFolds(modules, foot: foot)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .coordinateSpace(name: Self.cardCoordinateSpace)
        .readerTreatment()
    }

    private func scopeConflictCallout(_ scope: Components.Schemas.ScopeConflictFacts) -> some View {
        SystemCallout {
            KeywordLabel(text: "Required Work Outside Scope")
            Text(scope.paths.joined(separator: ", "))
                .font(FreesideFont.readerBody)
            Group {
                Text("Allowed paths: \(scope.declared_paths.joined(separator: ", "))")
                Text("Candidate: \(AttentionDisplay.shortRevision(scope.head_sha))")
                Text(
                    "Answer to keep scope and record the unmet work. To widen scope, stop and start a new run with a newly approved path policy."
                )
            }
            .font(FreesideFont.readerContext)
        }
        .foregroundStyle(Color.ink)
        .fixedSize(horizontal: false, vertical: true)
    }

    private func questionHeading(_ modules: CardModules, foot: CardFoot) -> some View {
        let item = modules.item
        let count = AgentQuestionPresentation(item)?.decisions.count ?? 0
        let title = count > 1 ? "Agent Questions" : "Agent Question"
        let carriesInfo = DecisionCardComposition.eyebrow(for: item).carriesInfo
        return ViewThatFits(in: .horizontal) {
            HStack(alignment: .firstTextBaseline, spacing: 12) {
                questionTitle(title, item: item, carriesInfo: carriesInfo, register: modules.register)
                Spacer(minLength: 0)
                questionHeadingTrailing(item, foot: foot)
            }
            VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                questionTitle(title, item: item, carriesInfo: carriesInfo, register: modules.register)
                questionHeadingTrailing(item, foot: foot)
            }
        }
        .copyMenu { eyebrowCopyMenu(item) }
    }

    @ViewBuilder
    private func questionTitle(
        _ title: String, item: Components.Schemas.AttentionItem, carriesInfo: Bool, register: UnverifiedRegister
    ) -> some View {
        if carriesInfo {
            UnverifiedLabel(
                text: title, carriesInfo: true,
                rendersInteractiveControls: register.rendersInteractiveControls, attribution: .spokenOnly)
        } else {
            ReaderHeading(title: title)
        }
    }

    @ViewBuilder
    private func questionHeadingTrailing(
        _ item: Components.Schemas.AttentionItem, foot: CardFoot
    ) -> some View {
        if AttentionDisplay.showsLifecycleBadge(item.status) {
            StatusBadge(status: item.status)
        }
        if foot.folds.aboveActions.contains(.evidence) {
            ReaderDisclosureToggle(
                title: "Evidence",
                spokenTitle: Self.evidenceSpokenLabel(
                    claims: foot.evidenceClaims.count, attachments: item.evidence_snapshot.count),
                isExpanded: evidenceExpanded)
        }
    }

    private func questionEvidence(
        _ modules: CardModules, claims: [Components.Schemas.AgentClaim]
    ) -> some View {
        let register = modules.register.withoutInfo
        return VStack(alignment: .leading, spacing: FootScale.rowGap) {
            if !claims.isEmpty {
                UnverifiedLabel(
                    text: "Agent Claims", carriesInfo: false,
                    rendersInteractiveControls: register.rendersInteractiveControls)
                foldedUnverifiedSentence(register)
            }
            evidenceRows(modules.item, claims: claims, register: register)
        }
        .font(FreesideFont.readerContext)
        .foregroundStyle(Color.inkDim)
        .textSelection(.enabled)
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    @ViewBuilder
    private func untypedQuestion(_ modules: CardModules) -> some View {
        let item = modules.item
        Text(AttentionDisplay.ask(item, effectProposalFacts: modules.effectProposalFacts))
            .font(FreesideFont.readerQuestion)
            .foregroundStyle(Color.ink)
            .fixedSize(horizontal: false, vertical: true)
        if modules.composition.drawsReason(for: item) {
            reasonUnderAsk(item, register: modules.register.at(.reason))
        }
        if let submitted = AgentQuestionPresentation.submittedAnswer(for: item, record: model.appliedRecord) {
            wholeAnswer(submitted)
        }
    }

    @ViewBuilder
    func questionPrompts(
        _ item: Components.Schemas.AttentionItem, register: UnverifiedRegister
    ) -> some View {
        if offersQuestionOptionChoice(item), let presentation = AgentQuestionPresentation(item) {
            QuestionForm(
                presentation: presentation, draft: $questionDraft, isEnabled: model.actionsEnabled)
        } else if let presentation = AgentQuestionPresentation(item), !presentation.decisions.isEmpty {
            let submitted = AgentQuestionPresentation.submittedAnswer(for: item, record: model.appliedRecord)
            VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
                ForEach(Array(presentation.decisions.enumerated()), id: \.offset) { index, decision in
                    if index > 0 {
                        ReaderRule()
                    }
                    VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
                        QuestionPrompt(decision: decision, index: index, count: presentation.decisions.count)
                        if case .perQuestion(let answers, _)? = submitted {
                            ReaderRecordedLine(label: "Answer", value: answers[index])
                        }
                        questionOptions(item, decision: decision, index: index)
                    }
                }
                if let submitted {
                    wholeAnswer(submitted)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        }
    }

    @ViewBuilder
    private func wholeAnswer(_ submitted: AgentQuestionPresentation.SubmittedAnswer) -> some View {
        switch submitted {
        case .perQuestion(_, let note):
            if let note {
                ReaderRecordedLine(label: "Note", value: note)
            }
        case .message(let message):
            ReaderRecordedLine(label: "Answer", value: message)
        case .unavailable:
            ReaderRecordedLine(
                label: "Answer", value: AgentQuestionPresentation.submittedAnswerUnavailable, isRecorded: false)
        }
    }

    @ViewBuilder
    private func questionOptions(
        _ item: Components.Schemas.AttentionItem, decision: AgentQuestionPresentation.Decision, index: Int
    ) -> some View {
        if !decision.options.isEmpty {
            if item.status == .open {
                offeredOptions(decision)
            } else {
                SentenceDisclosure(
                    label: "Choices Offered", isExpanded: disclosure(.questionOptions(index))
                ) {
                    offeredOptions(decision)
                }
            }
        }
    }

    private func offeredOptions(_ decision: AgentQuestionPresentation.Decision) -> some View {
        ChoiceList<String?>(
            accessibilityLabel: "Choices offered for \(decision.question)",
            options: decision.options.map { option in
                .init(
                    value: option.label, label: option.label, consequence: option.tradeoffs,
                    mark: option.recommended ? Self.recommendedOptionMark : nil, key: .number(option.number),
                    spokenLabel: Self.agentQuestionOptionAccessibilityLabel(option, number: option.number),
                    register: .quote)
            },
            selection: .constant(nil), isInert: true, style: .quiet)
    }
}

private struct QuestionForm: View {
    let presentation: AgentQuestionPresentation
    @Binding var draft: AgentQuestionDraft
    let isEnabled: Bool
    @FocusState private var focusedQuestion: Int?
    @AccessibilityFocusState private var spokenQuestion: Int?
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    private var count: Int { presentation.decisions.count }

    var body: some View {
        VStack(alignment: .leading, spacing: ReaderScale.sectionGap) {
            ForEach(Array(presentation.decisions.enumerated()), id: \.offset) { index, decision in
                if index > 0 {
                    ReaderRule()
                }
                question(decision, index: index)
            }
            if let note = draft.writtenNote {
                if count > 1 {
                    ReaderRule()
                }
                sharedNote(note)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .onChange(of: focusedQuestion) { _, focused in
            if let focused { draft.activate(focused) }
        }
    }

    private func question(_ decision: AgentQuestionPresentation.Decision, index: Int) -> some View {
        let picked = draft.compactAnswer(at: index, in: presentation)
        let editSitsBelow = dynamicTypeSize.isAccessibilitySize
        return VStack(alignment: .leading, spacing: ReaderScale.groupGap) {
            HStack(alignment: .firstTextBaseline, spacing: 16) {
                QuestionPrompt(decision: decision, index: index, count: count, showsReason: picked == nil)
                    .accessibilityFocused($spokenQuestion, equals: index)
                if picked != nil, !editSitsBelow {
                    editButton(index)
                }
            }
            .id(DecisionDetailView.ScrollTarget.question(index))
            if let picked {
                ReaderRecordedLine(label: "Answer", value: picked, isPick: true)
                if editSitsBelow {
                    editButton(index)
                }
            } else {
                choiceList(decision, index: index)
            }
        }
    }

    private func editButton(_ index: Int) -> some View {
        Button {
            draft.activate(index)
            spokenQuestion = index
            Task { focusedQuestion = index }
        } label: {
            ReaderLink(title: Text("Edit"), color: .inkDim)
                .readerTapTarget()
        }
        .buttonStyle(.plain)
        .freesideFocusRing(cornerRadius: 4)
        .fixedSize()
        .disabled(!isEnabled)
        .accessibilityLabel("Edit answer to question \(index + 1)")
    }

    private func sharedNote(_ note: String) -> some View {
        VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
            ReaderRecordedLine(label: "Note", value: note)
            Text(noteScope)
                .font(FreesideFont.readerContext)
                .foregroundStyle(Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
        }
    }

    private var noteScope: String {
        switch count {
        case 1: "The note goes with your answer."
        case 2: "One note goes with both answers."
        default: "One note goes with all \(count) answers."
        }
    }

    private func choiceList(_ decision: AgentQuestionPresentation.Decision, index: Int) -> some View {
        let options: [ChoiceList<AgentQuestionPresentation.Choice?>.Option] =
            decision.options.map {
                .init(
                    value: .option($0.label), label: $0.label, consequence: $0.tradeoffs,
                    mark: $0.recommended ? DecisionDetailView.recommendedOptionMark : nil, key: .number($0.number),
                    spokenLabel: DecisionDetailView.agentQuestionOptionAccessibilityLabel($0, number: $0.number),
                    register: .quote)
            } + [
                .init(
                    value: .other, label: AgentQuestionPresentation.writeOwnAnswerLabel,
                    consequence: "Your words go in the note.", key: .writing, register: .item)
            ]
        return ChoiceList(
            accessibilityLabel: "Answer to \(decision.question)",
            options: options,
            selection: Binding(
                get: { draft.choices(in: presentation)[index] },
                set: { choice in
                    if let choice { draft.pick(choice, at: index, in: presentation) }
                }),
            style: .quiet,
            onPress: { moveOn(from: index) }
        )
        .focused($focusedQuestion, equals: index)
        .disabled(!isEnabled)
    }

    private func moveOn(from index: Int) {
        let hadKeyboard = focusedQuestion == index
        guard let next = draft.moveOn(from: index, in: presentation) else { return }
        spokenQuestion = next
        if hadKeyboard { focusedQuestion = next }
    }
}

private struct QuestionPrompt: View {
    let decision: AgentQuestionPresentation.Decision
    let index: Int
    let count: Int
    var showsReason = true

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            if count > 1 {
                Text("\(index + 1).")
                    .font(FreesideFont.readerQuestion)
                    .foregroundStyle(Color.ink)
                    .fixedSize()
                    .accessibilityHidden(true)
            }
            VStack(alignment: .leading, spacing: ReaderScale.lineGap) {
                Text(decision.question)
                    .font(FreesideFont.readerQuestion)
                    .foregroundStyle(Color.ink)
                    .accessibilityLabel(
                        count > 1
                            ? "Question \(index + 1) of \(count): \(decision.question)" : decision.question
                    )
                    .accessibilityAddTraits(.isHeader)
                if showsReason {
                    Text(DecisionCardComposition.reasonLine(decision.whyBlocking))
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                }
                if let previous = decision.previousAnswer {
                    Text(DecisionDetailView.previousAnswerLine(previous))
                        .font(FreesideFont.readerContext)
                        .foregroundStyle(Color.inkDim)
                        .lineLimit(3)
                }
            }
            .fixedSize(horizontal: false, vertical: true)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

struct ReaderRecordedLine: View {
    let label: String
    let value: String
    var isRecorded = true
    var isPick = false
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        let layout =
            dynamicTypeSize.isAccessibilitySize
            ? AnyLayout(VStackLayout(alignment: .leading, spacing: 4))
            : AnyLayout(HStackLayout(alignment: .firstTextBaseline, spacing: 12))
        layout {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                if isPick {
                    Image(systemName: "checkmark.circle.fill")
                        .font(FreesideFont.readerChoice)
                        .foregroundStyle(Color.ink)
                }
                Text(label)
                    .font(FreesideFont.readerContext)
                    .foregroundStyle(Color.inkDim)
                    .frame(minWidth: 48, alignment: .leading)
            }
            Text(value)
                .font(isRecorded ? FreesideFont.readerChoice : FreesideFont.readerBody)
                .foregroundStyle(isRecorded ? Color.ink : Color.inkDim)
                .fixedSize(horizontal: false, vertical: true)
                .textSelection(.enabled)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .accessibilityElement(children: .ignore)
        .accessibilityAddTraits(.isStaticText)
        .accessibilityLabel("\(isPick ? "Picked answer" : label): \(value)")
    }
}
