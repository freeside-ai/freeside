import Foundation
import FreesideAPI
import Testing

@testable import FreesideModel

@Suite struct RolePickerTests {
    typealias Selection = AgentChoiceDisplay.Selection
    let catalog = UsageFixtures.defaultAgentCatalog()
    let policy = UsageFixtures.defaultRoutingPolicy()
    private static let mac = UsageFixtures.readingCollectorID
    private static let mini = UsageFixtures.readingSecondEnrollmentID
    private static let codex = UsageFixtures.unsupportedCollectorID
    private static let now = Date(timeIntervalSince1970: 1_786_502_400)

    private func rows(
        _ picker: RolePicker, catalog: AgentChoiceDisplay.Catalog?,
        pools: [Components.Schemas.UsagePoolSnapshot] = UsageFixtures.defaultUsagePools()
    ) -> [RolePicker.EnrollmentRow] {
        picker.enrollmentRows(
            catalog: catalog, policy: policy, pools: pools, now: Self.now,
            locale: Locale(identifier: "en_US_POSIX"), timeZone: TimeZone(identifier: "UTC")!)
    }

    @Test func aPickStagesThroughTheSharedRuleAndWritesNothingElse() {
        var picker = RolePicker.draft(role: .implementer, chosen: nil, catalog: catalog)
        #expect(picker.staged == .lineup && picker.chosenRow == .lineup)

        picker.pick(.enrollment(Self.codex), catalog: catalog)
        let codex = AgentChoiceDisplay.choosing(enrollment: Self.codex, role: .implementer, catalog: catalog)
        #expect(picker.staged.selection == codex && picker.chosenRow == .enrollment(Self.codex))
        picker.pick(.model("gpt-mini"), catalog: catalog)
        #expect(picker.staged.selection == UsageFixtures.selection(Self.codex, "gpt-mini", "harness_default"))
        picker.pick(.model("gpt-codex"), catalog: catalog)
        picker.pick(.effort("high"), catalog: catalog)
        #expect(picker.staged.selection == UsageFixtures.selection(Self.codex, "gpt-codex", "high"))
        #expect(picker.confirmation(catalog: catalog) == .ready(picker.staged.selection))

        picker.pick(.enrollment(nil), catalog: catalog)
        #expect(picker.staged == .lineup)
        #expect(picker.confirmation(catalog: catalog) == .ready(nil))
        picker.pick(.model("gpt-codex"), catalog: catalog)
        #expect(picker.staged == .lineup)
    }

    @Test func aRunningTasksConfirmIsOffWhileTheStagedPickIsItsLine() {
        let line = UsageFixtures.agentSelection("codex-primary")
        var reviewer = RolePicker.change(role: .reviewer, current: line, byName: nil, catalog: catalog)
        let unchanged = RolePicker.Confirmation.blocked("The reviewer runs on this now.")
        #expect(reviewer.confirmation(catalog: catalog) == unchanged)
        reviewer.pick(.effort(line.effort), catalog: catalog)
        #expect(reviewer.confirmation(catalog: catalog) == unchanged)

        reviewer.pick(.enrollment(Self.mac), catalog: catalog)
        #expect(
            reviewer.confirmation(catalog: catalog)
                == .ready(AgentChoiceDisplay.choosing(enrollment: Self.mac, role: .reviewer, catalog: catalog)))
        reviewer.pick(.enrollment(Self.codex), catalog: catalog)
        #expect(reviewer.confirmation(catalog: catalog) == unchanged)
        reviewer.pick(.enrollment(nil), catalog: catalog)
        #expect(reviewer.confirmation(catalog: catalog) == .ready(nil))

        var specifier = RolePicker.change(role: .specifier, current: nil, byName: nil, catalog: catalog)
        #expect(specifier.confirmation(catalog: catalog) == .blocked("The specifier runs on this now."))
        specifier.pick(.enrollment(nil), catalog: catalog)
        #expect(specifier.confirmation(catalog: catalog) == .blocked("The specifier runs on this now."))
    }

    @Test func aLineSetByNameShowsItsAgentAndAnyPickReplacesIt() {
        var picker = RolePicker.change(role: .implementer, current: nil, byName: "claude-primary", catalog: catalog)
        #expect(picker.chosenRow == .byName)
        let shown = rows(picker, catalog: catalog)
        #expect(shown.prefix(2).map(\.id) == [.lineup, .byName])
        #expect(
            shown[1] == .init(id: .byName, label: "claude-primary", detail: "set by name", isEnabled: false, usage: nil)
        )
        #expect(picker.modelPills(catalog: catalog).isEmpty && picker.effortPills(catalog: catalog).isEmpty)
        #expect(picker.confirmation(catalog: catalog) == .blocked("The implementer runs on this now."))

        picker.pick(.model("claude-opus"), catalog: catalog)
        #expect(picker.staged == .byName("claude-primary"))
        picker.pick(.enrollment(nil), catalog: catalog)
        #expect(picker.confirmation(catalog: catalog) == .ready(nil))
        picker.pick(.enrollment(Self.codex), catalog: catalog)
        #expect(
            picker.confirmation(catalog: catalog)
                == .ready(AgentChoiceDisplay.choosing(enrollment: Self.codex, role: .implementer, catalog: catalog)))
    }

    @Test func aLineNamingTheResolvedModelIsUnchangedByThatModelsPick() throws {
        var resolved = catalog
        resolved.enrollments[0].discovery?.value1.models[0].resolved_model = "claude-opus-5-5"
        resolved.lineup[1].selection.model_id = "claude-opus-5-5"
        let restaged = try #require(
            AgentChoiceDisplay.choosing(enrollment: Self.mac, role: .implementer, catalog: resolved))
        #expect(restaged.model_id == "claude-opus")
        let line = Selection(enrollment_id: Self.mac, model_id: "claude-opus-5-5", effort: restaged.effort)

        var picker = RolePicker.change(role: .implementer, current: line, byName: nil, catalog: resolved)
        picker.pick(.enrollment(Self.codex), catalog: resolved)
        picker.pick(.enrollment(Self.mac), catalog: resolved)
        #expect(picker.staged == .selection(restaged))
        #expect(picker.confirmation(catalog: resolved) == .blocked("The implementer runs on this now."))
    }

    @Test func aByNameLineChangedWhileOpenAsksForAPick() {
        var picker = RolePicker.change(role: .implementer, current: nil, byName: "claude-primary", catalog: catalog)
        picker.mode = .change(current: UsageFixtures.agentSelection("codex-primary"), byName: nil)
        #expect(
            picker.confirmation(catalog: catalog)
                == .blocked("The implementer changed while this was open. Pick what it should run on."))
    }

    @Test func theConfirmIsOffWhenTheLiveCatalogNoLongerOffersTheStagedPick() {
        let retired = UsageFixtures.selection(Self.mac, "claude-retired", "high")
        #expect(
            RolePicker.draft(role: .implementer, chosen: retired, catalog: catalog).confirmation(catalog: catalog)
                == .blocked("\(Self.mac) no longer offers claude-retired."))
        let sonnetMax = UsageFixtures.selection(Self.mac, "claude-sonnet", "max")
        #expect(
            RolePicker.draft(role: .reviewer, chosen: sonnetMax, catalog: catalog).confirmation(catalog: catalog)
                == .blocked("claude-sonnet on \(Self.mac) no longer offers max effort."))

        var picker = RolePicker.change(
            role: .reviewer, current: UsageFixtures.agentSelection("codex-primary"), byName: nil, catalog: catalog)
        picker.pick(.enrollment(Self.mac), catalog: catalog)
        var dropped = catalog
        dropped.enrollments.removeAll { $0.enrollment_id == Self.mac }
        #expect(picker.confirmation(catalog: dropped) == .blocked("The daemon no longer holds \(Self.mac)."))
    }

    @Test func aLowEnrollmentShowsWhatIsLeftAndAFilledMeter() throws {
        var pools = UsageFixtures.alternatesUsagePools(now: Self.now)
        let current = try #require(pools.firstIndex { $0.pool.id == UsageFixtures.currentPoolID })
        pools[current].pool.windows[0].used_percent = 90
        let shown = rows(
            RolePicker.draft(role: .implementer, chosen: nil, catalog: catalog), catalog: catalog, pools: pools)
        guard case .window(let capacity, _) = shown[2].usage else {
            Issue.record("expected a window")
            return
        }
        #expect(capacity.name == "5-hour" && capacity.value == "10% left")
        #expect(capacity.left == 10 && capacity.level == .low)
    }

    @Test func theDefaultShowsTheLineupsModelAndEffortReadOnly() {
        let picker = RolePicker.draft(role: .implementer, chosen: nil, catalog: catalog)
        let models = picker.modelPills(catalog: catalog)
        #expect(models.map(\.id) == ["claude-opus", "claude-sonnet"])
        #expect(models.map(\.isChosen) == [true, false])
        #expect(models.allSatisfy { !$0.isEnabled })
        let efforts = picker.effortPills(catalog: catalog)
        #expect(efforts.map(\.label) == ["harness default", "low", "medium", "high", "xhigh", "max"])
        #expect(efforts.filter(\.isChosen).map(\.id) == ["high"])
        #expect(efforts.allSatisfy { !$0.isEnabled })
        #expect(picker.shownEnrollment(catalog: catalog) == Self.mac)

        let treeless = UsageFixtures.treelessAgentCatalog()
        let bare = RolePicker.draft(role: .implementer, chosen: nil, catalog: treeless)
        #expect(bare.modelPills(catalog: treeless).isEmpty && bare.effortPills(catalog: treeless).isEmpty)
        #expect(rows(bare, catalog: treeless)[0].detail == "lineup or routing policy")

        var chosen = picker
        chosen.pick(.enrollment(Self.mac), catalog: catalog)
        #expect(chosen.modelPills(catalog: catalog).allSatisfy { $0.isEnabled })
        #expect(chosen.effortPills(catalog: catalog).filter(\.isChosen).map(\.id) == ["harness_default"])
    }

    @Test func aNewerCatalogKeepsEveryControlInTheSlotItOpenedIn() throws {
        var picker = RolePicker.draft(role: .implementer, chosen: nil, catalog: catalog)
        picker.pick(.enrollment(Self.mac), catalog: catalog)
        picker.pick(.model("claude-opus"), catalog: catalog)

        var newer = catalog
        newer.enrollments.removeAll { $0.enrollment_id == Self.mini }
        var added = newer.enrollments[1]
        added.enrollment_id = "enrollment-new"
        newer.enrollments.insert(added, at: 0)
        var models = try #require(newer.enrollments[1].discovery?.value1.models)
        #expect(newer.enrollments[1].enrollment_id == Self.mac)
        models.removeAll { $0.id == "claude-sonnet" }
        models[0].effort_levels = ["max", "high", "turbo"]
        models.insert(
            .init(id: "claude-haiku", resolved_model: nil, display_name: "Haiku", effort_levels: ["low"]), at: 0)
        newer.enrollments[1].discovery?.value1.models = models
        picker.absorb(catalog: newer)

        let shown = rows(picker, catalog: newer)
        #expect(
            shown.map(\.id) == [
                .lineup, .enrollment(Self.mac), .enrollment(Self.mini), .enrollment(Self.codex),
                .enrollment("enrollment-new"),
            ])
        #expect(
            shown[2]
                == .init(
                    id: .enrollment(Self.mini), label: Self.mini, detail: "not offered", isEnabled: false, usage: nil))
        let pills = picker.modelPills(catalog: newer)
        #expect(pills.map(\.id) == ["claude-opus", "claude-sonnet", "claude-haiku"])
        #expect(pills.map(\.isEnabled) == [true, false, true])
        #expect(pills[1].label == "claude-sonnet · not offered")
        let efforts = picker.effortPills(catalog: newer)
        #expect(efforts.map(\.id) == ["harness_default", "low", "medium", "high", "xhigh", "max", "turbo"])
        #expect(efforts.map(\.isEnabled) == [true, false, false, true, false, true, true])
    }

    @Test func aChoiceDroppedBeforeThePickerOpenedKeepsARow() {
        let gone = UsageFixtures.selection("enrollment-gone", "claude-opus", "high")
        let picker = RolePicker.draft(role: .implementer, chosen: gone, catalog: catalog)
        #expect(picker.chosenRow == .enrollment("enrollment-gone"))
        #expect(
            rows(picker, catalog: catalog).last
                == .init(
                    id: .enrollment("enrollment-gone"), label: "enrollment-gone", detail: "not offered",
                    isEnabled: false, usage: nil))
        #expect(
            picker.modelPills(catalog: catalog) == [
                .init(id: "claude-opus", label: "claude-opus · not offered", isChosen: true, isEnabled: false)
            ])
    }

    @Test func theFooterNamesTheWholeTupleTheConfirmWrites() {
        var draft = RolePicker.draft(role: .implementer, chosen: nil, catalog: catalog)
        #expect(
            draft.footer(catalog: catalog, policy: policy) == [
                .init(keyword: "Runs on", text: "lineup \(Self.mac) · Opus · high or routing policy")
            ])
        draft.pick(.enrollment(Self.codex), catalog: catalog)
        #expect(
            draft.footer(catalog: catalog, policy: policy) == [
                .init(keyword: "Runs on", text: "\(Self.codex) · GPT Codex · harness default")
            ])
        #expect(
            RolePicker.draft(role: .implementer, chosen: nil, catalog: nil).footer(catalog: nil, policy: policy) == [
                .init(keyword: "Runs on", text: "Default")
            ])

        var change = RolePicker.change(
            role: .reviewer, current: UsageFixtures.agentSelection("codex-primary"), byName: nil, catalog: catalog)
        change.pick(.enrollment(Self.mac), catalog: catalog)
        #expect(
            change.footer(catalog: catalog, policy: policy) == [
                .init(keyword: "Now", text: "\(Self.codex) · GPT Codex · harness default"),
                .init(keyword: "New", text: "\(Self.mac) · Opus · harness default"),
            ])
        change.mode = .change(current: nil, byName: "claude-primary")
        #expect(
            change.footer(catalog: catalog, policy: nil).first
                == .init(keyword: "Now", text: "claude-primary · set by name"))
    }
}
