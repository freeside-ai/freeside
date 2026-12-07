import SwiftUI

struct DecisionFlowSettingsView: View {
    let preferences: DecisionFlowPreferences
    var rendersInteractiveControls = true

    var body: some View {
        @Bindable var preferences = preferences
        SettingsSection(keyword: "Decision flow") {
            SettingsGroup(["advance"]) { _ in
                SettingsRow(
                    label: "Advance to the next item",
                    line:
                        "After a decision is applied, open the next item that needs you instead of returning to the list."
                ) {
                    if rendersInteractiveControls {
                        Toggle("Advance to the next item", isOn: $preferences.advancesToNextItem)
                            .labelsHidden()
                            .toggleStyle(.switch)
                    } else {
                        SettingsToggleStandIn(isOn: preferences.advancesToNextItem)
                    }
                }
            }
        }
    }
}
