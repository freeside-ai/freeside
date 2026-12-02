import Foundation
import OpenAPIRuntime

/// Fixtures for the `GET /settings` read surface (api/openapi.yaml SettingsSnapshot).
public enum SettingsFixtures {
    /// Instance section names in `domain.AllInstanceSettingsSections` order.
    public static let instanceSectionNames: [String] = [
        "host_tools", "images", "seed_root", "prompts", "agent_tree", "review",
        "judgment", "timeouts", "manual_submission_config", "build",
        "macos_verification", "execution_pause", "cordoned_launches",
        "execution", "image_builds", "agent_base", "cordon",
        "execution_host_launcher",
    ]

    /// Project section names in `domain.AllProjectSettingsSections` order.
    public static let projectSectionNames: [String] = [
        "repository", "allowed_paths", "approved_recipe", "agent_image",
        "recipe_binding", "hand_back_label", "writer_class", "enabled",
        "simulator", "desktop_control",
    ]

    /// The mock's default instance settings record: object and bare-string set
    /// sections alongside unset sections.
    public static func defaultInstanceRecord() -> Components.Schemas.SettingsRecord {
        let set: [String: (value: OpenAPIValueContainer, revision: Int, offset: TimeInterval)] = [
            "host_tools": (jsonValue(["container": "/usr/local/bin/container"]), 1, 1_100),
            "seed_root": (jsonValue("/rig/seed"), 2, 1_200),
        ]
        return .init(revision: 2, sections: buildSections(names: instanceSectionNames, set: set))
    }

    /// The mock's default project settings records: one project holding object,
    /// string-array, and bare-string set sections alongside unset sections.
    public static func defaultProjectRecords() -> [Components.Schemas.ProjectSettingsRecord] {
        let repository: [String: any Sendable] = [
            "repo": "freeside-ai/freeside",
            "repository_id": 4242,
            "base_ref": "main",
        ]
        let set: [String: (value: OpenAPIValueContainer, revision: Int, offset: TimeInterval)] = [
            "repository": (jsonValue(repository), 1, 1_300),
            "allowed_paths": (jsonValue(["daemon/**", "app/**"]), 2, 1_400),
            "approved_recipe": (jsonValue(AttentionFixtures.approvedRecipeDigest), 3, 1_500),
        ]
        return [
            .init(
                project_id: WorkflowPolicyFixtures.projectID,
                revision: 3,
                sections: buildSections(names: projectSectionNames, set: set))
        ]
    }

    private static func buildSections(
        names: [String],
        set: [String: (value: OpenAPIValueContainer, revision: Int, offset: TimeInterval)]
    ) -> [Components.Schemas.SettingsSection] {
        names.map { name in
            guard let entry = set[name] else {
                return .init(section: name, value: nil, set_by: nil, set_at: nil, set_revision: nil)
            }
            return .init(
                section: name,
                value: entry.value,
                set_by: "cli:operator",
                set_at: date(entry.offset),
                set_revision: entry.revision)
        }
    }

    private static func jsonValue(_ raw: (any Sendable)?) -> OpenAPIValueContainer {
        do {
            return try OpenAPIValueContainer(unvalidatedValue: raw)
        } catch {
            preconditionFailure("invalid static settings fixture value: \(error)")
        }
    }

    private static func date(_ offset: TimeInterval) -> Date {
        Date(timeIntervalSince1970: 1_786_502_400 + offset)
    }
}
