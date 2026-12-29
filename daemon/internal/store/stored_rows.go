package store

import (
	"context"
	"fmt"
	"time"

	"github.com/freeside-ai/freeside/daemon/internal/domain"
)

type StoredRowReport struct {
	Failed    []string
	Walked    int
	NotWalked int
}

func (s *Store) DecodeStoredRows(ctx context.Context) (StoredRowReport, error) {
	report := StoredRowReport{NotWalked: len(notWalkedTables)}
	for _, kind := range storedRowKinds {
		if err := ctx.Err(); err != nil {
			return StoredRowReport{}, err
		}
		report.Walked++
		if err := kind.run(ctx, s); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return StoredRowReport{}, ctxErr
			}
			report.Failed = append(report.Failed, kind.name)
		}
	}
	return report, nil
}

func (kind storedRowKind) run(ctx context.Context, s *Store) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			err = fmt.Errorf("kind %q panicked", kind.name)
		}
	}()
	return kind.walk(ctx, s)
}

type storedRowKind struct {
	name   string
	tables []string
	walk   func(context.Context, *Store) error
}

var notWalkedTables = map[string]string{
	"schema_migrations":               "the migration ledger, which Open validates before any read",
	"legacy_candidate_authorizations": "retired authorizations kept for audit; no read decodes them",
	"local_backup_checkpoint_marker":  "marks a backup file and is read only from a backup, never the live database",
	"local_backup_restore_marker":     "marks a backup file and is read only from a backup, never the live database",
}

type rowKey struct {
	s [3]string
	n [3]int64
}

func (tx *ReadTx) storedKeys(ctx context.Context, query, shape string) ([]rowKey, error) {
	rows, err := tx.tx.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var keys []rowKey
	for rows.Next() {
		var key rowKey
		dests := make([]any, 0, len(shape))
		var strings, ints int
		for _, column := range shape {
			switch column {
			case 's':
				dests = append(dests, &key.s[strings])
				strings++
			case 'n':
				dests = append(dests, &key.n[ints])
				ints++
			default:
				return nil, fmt.Errorf("key shape %q: unknown column %q", shape, column)
			}
		}
		if err := rows.Scan(dests...); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

func inRead(fn func(context.Context, *ReadTx) error) func(context.Context, *Store) error {
	return func(ctx context.Context, s *Store) error {
		return s.Read(ctx, func(tx *ReadTx) error { return fn(ctx, tx) })
	}
}

func eachKey(query, shape string, visit func(context.Context, *ReadTx, rowKey) error) func(context.Context, *Store) error {
	return inRead(func(ctx context.Context, tx *ReadTx) error {
		keys, err := tx.storedKeys(ctx, query, shape)
		if err != nil {
			return err
		}
		for _, key := range keys {
			if err := visit(ctx, tx, key); err != nil {
				return err
			}
		}
		return nil
	})
}

func discard[T any](_ T, err error) error { return err }

func discard2[T, U any](_ T, _ U, err error) error { return err }

func discard3[T, U, V any](_ T, _ U, _ V, err error) error { return err }

var storedRowKinds = []storedRowKind{
	{"automation controls", []string{"automation_controls"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.AutomationControl], `SELECT id,body FROM automation_controls`))
	})},
	{"automation grants", []string{"automation_grants"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.AutomationGrant], `SELECT id,body FROM automation_grants`))
	})},
	{"automation snapshots", []string{"automation_snapshots"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.AutomationSnapshot], `SELECT id,body FROM automation_snapshots`))
	})},
	{"automation events", []string{"automation_events"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.AutomationEvent], `SELECT id,body FROM automation_events`))
	})},
	{"automation progress", []string{"automation_progress"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.AutomationProgress], `SELECT id,body FROM automation_progress`))
	})},
	{"external hand-back labels", []string{"external_hand_back_labels"}, eachKey(`SELECT publication FROM external_hand_back_labels`, "s", func(ctx context.Context, tx *ReadTx, k rowKey) error {
		return discard2(tx.ExternalHandBackLabel(ctx, k.s[0]))
	})},
	{"landing decisions", []string{"landing_hand_backs"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.LandingHandBack], `SELECT id,body FROM landing_hand_backs`))
	})},
	{"landing confirmations", []string{"landing_confirmations"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.LandingConfirmation], `SELECT id,body FROM landing_confirmations`))
	})},
	{"landing consumptions", []string{"landing_consumptions"}, eachKey(`SELECT publication FROM landing_consumptions`, "s", func(ctx context.Context, tx *ReadTx, k rowKey) error {
		return discard(tx.GetOutbox(ctx, k.s[0]))
	})},
	{"repair returns", []string{"landing_repair_returns"}, eachKey(`SELECT decision FROM landing_repair_returns`, "s", func(ctx context.Context, tx *ReadTx, k rowKey) error {
		return discard(tx.LandingDecision(ctx, domain.Digest(k.s[0])))
	})},
	{"repair slots", []string{"landing_repair_slots"}, eachKey(`SELECT repository,pr FROM landing_repair_slots`, "nn", func(ctx context.Context, tx *ReadTx, k rowKey) error {
		return discard2(tx.RepairSlot(ctx, k.n[0], int(k.n[1])))
	})},
	{"landing steps", []string{"landing_steps"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.LandingStep], `SELECT id,body FROM landing_steps`))
	})},
	{"landing merges", []string{"landing_merges"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.LandingMerge], `SELECT id,body FROM landing_merges`))
	})},
	{"work unit landing proofs", []string{"work_unit_landing_proofs"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.WorkUnitLandingProof], `SELECT id,body FROM work_unit_landing_proofs`))
	})},
	{"automation transitions", []string{"automation_transitions"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.LandingTransition], `SELECT id,body FROM automation_transitions`))
	})},
	{"automation judgments", []string{"automation_judgments"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanJudgment, judgmentRows))
	})},
	{"automation advice", []string{"automation_advice"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.AutomationAdvice], `SELECT id,body FROM automation_advice`))
	})},
	{"automation holds", []string{"automation_holds"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.AutomationHold], `SELECT id,body FROM automation_holds`))
	})},
	{"automation effects", []string{"automation_effects"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.AutomationEffect], `SELECT id,body FROM automation_effects`))
	})},
	{"automation obligations", []string{"automation_obligations"}, eachKey(`SELECT id FROM automation_obligations`, "s", func(ctx context.Context, tx *ReadTx, k rowKey) error {
		return discard(tx.AutomationEffect(ctx, domain.Digest(k.s[0])))
	})},
	{"automation attempts", []string{"automation_attempts"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.AutomationIntent], `SELECT id,body FROM automation_attempts`))
	})},
	{"automation receipts", []string{"automation_receipts"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomation[domain.AutomationReceipt], `SELECT id,body FROM automation_receipts`))
	})},
	{"automation occurrences", []string{"automation_occurrences"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(queryAll(ctx, tx.tx, scanAutomationOccurrence, automationOccurrencesSQL))
	})},
	{"automation dismissals", []string{"automation_dismissals"}, eachKey(`SELECT notice FROM automation_dismissals`, "s", func(ctx context.Context, tx *ReadTx, k rowKey) error {
		return discard(scanAutomation[domain.AutomationHold](tx.tx.QueryRowContext(ctx, `SELECT id,body FROM automation_holds WHERE id=?`, k.s[0])))
	})},
	{"automation revocations", []string{"automation_revocations"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.AutomationRevocations(ctx))
	})},
	{"server state", []string{"server_state"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.ServerState(ctx))
	})},
	{"memory budget", []string{"memory_budget"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard2(tx.MemoryBudget(ctx))
	})},
	{"routing policy", []string{"routing_policies"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.RoutingPolicyRevisions(ctx))
	})},
	{"workflow policy", []string{"workflow_policy_revisions"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.WorkflowPolicyLayers(ctx))
	})},
	{"unattended operation transition", []string{"unattended_operation_transitions"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard2(tx.LatestUnattendedOperationTransition(ctx))
	})},
	{"daemon start", []string{"daemon_starts"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.RecentDaemonStarts(ctx))
	})},
	{"update drain transition", []string{"update_drain_transitions"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.UpdateDrainInForce(ctx))
	})},
	{"cordon adoption", []string{"cordon_adoptions"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.CordonAdoptions(ctx))
	})},
	{"outbox entry", []string{"outbox"}, eachKey(`SELECT idempotency_key FROM outbox`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error { return discard(tx.GetOutbox(ctx, k.s[0])) })},
	{"inbox entry", []string{"inbox"}, eachKey(`SELECT idempotency_key FROM inbox`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error { return discard(tx.GetInbox(ctx, k.s[0])) })},
	{"project", []string{"projects"}, eachKey(`SELECT project_id FROM projects`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetProject(ctx, domain.ProjectID(k.s[0])))
		})},
	{"manual submission", []string{"manual_submissions"}, eachKey(`SELECT identity FROM manual_submissions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetManualSubmission(ctx, k.s[0]))
		})},

	{"device", []string{"devices"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		devices, err := tx.ListDevices(ctx)
		if err != nil {
			return err
		}
		for _, device := range devices {
			if err := discard2(tx.GetDeviceSnapshot(ctx, device.Value.ID)); err != nil {
				return err
			}
		}
		return nil
	})},
	{"device credential", []string{"device_credentials"}, eachKey(`SELECT device_id FROM device_credentials`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetDeviceCredential(ctx, domain.DeviceID(k.s[0])))
		})},
	{"device capability contract", []string{"device_capability_contracts"}, eachKey(`SELECT device_id FROM device_capability_contracts`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetDeviceCapabilityContract(ctx, domain.DeviceID(k.s[0])))
		})},
	{"device notification preference", []string{"device_notification_preferences"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.ListDeviceNotificationPreferences(ctx))
	})},
	{"device activity", []string{"device_activity"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.ListDeviceActivity(ctx))
	})},
	{"pairing code", []string{"pairing_codes"}, eachKey(`SELECT code_hash FROM pairing_codes`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetPairingCode(ctx, domain.Digest(k.s[0])))
		})},
	{"client enrollment", []string{"client_enrollments"}, eachKey(`SELECT id FROM client_enrollments`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetClientEnrollment(ctx, domain.ClientEnrollmentID(k.s[0])))
		})},
	{"client enrollment generation", []string{"client_enrollment_generations"}, eachKey(`SELECT enrollment_id, ordinal FROM client_enrollment_generations`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetEnrollmentGeneration(ctx, domain.ClientEnrollmentID(k.s[0]), int(k.n[0])))
		})},
	{"generation integrity mark", []string{"generation_integrity_marks"}, eachKey(`SELECT DISTINCT enrollment_id, ordinal FROM generation_integrity_marks`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GenerationIntegrityMarks(ctx, domain.ClientEnrollmentID(k.s[0]), int(k.n[0])))
		})},
	{"antigravity call approval", []string{"antigravity_call_approvals", "antigravity_call_approval_kinds"}, eachKey(`SELECT enrollment_id, generation_ordinal FROM antigravity_call_approvals`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetAntigravityCallApproval(ctx, domain.ClientEnrollmentID(k.s[0]), int(k.n[0])))
		})},
	{"cli-held home lease", []string{"cli_held_home_leases"}, eachKey(`SELECT enrollment_id, execution_host_id FROM cli_held_home_leases`, "ss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetCLIHeldHomeLease(ctx, domain.ClientEnrollmentID(k.s[0]), domain.ExecutionHostID(k.s[1])))
		})},
	{"cli-held home hold", []string{"cli_held_home_holds"}, eachKey(`SELECT enrollment_id, execution_host_id, holder FROM cli_held_home_holds`, "sss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetCLIHeldHomeHold(ctx, domain.ClientEnrollmentID(k.s[0]), domain.ExecutionHostID(k.s[1]), domain.InvocationID(k.s[2])))
		})},
	{"cli-held sign-in lapse", []string{"cli_held_sign_in_lapses"}, eachKey(`SELECT enrollment_id, generation_ordinal FROM cli_held_sign_in_lapses`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetSignInLapse(ctx, domain.ClientEnrollmentID(k.s[0]), int(k.n[0])))
		})},
	{"discovered model catalog", []string{"discovered_model_catalogs"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.ListDiscoveredModelCatalogs(ctx))
	})},
	{"comprehension", []string{"comprehension_events", "comprehension_defects"}, decodeComprehensionRows},

	{"auth identity", []string{"auth_identities"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		identities, err := tx.ListAuthIdentities(ctx)
		if err != nil {
			return err
		}
		for _, identity := range identities {
			if err := discard(tx.GetAuthIdentity(ctx, identity.ID)); err != nil {
				return err
			}
		}
		return nil
	})},
	{"auth store mutation lease", []string{"auth_store_mutation_leases"}, eachKey(`SELECT auth_identity_id FROM auth_store_mutation_leases`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetAuthStoreMutationLease(ctx, domain.AuthIdentityID(k.s[0])))
		})},
	{"auth store read hold", []string{"auth_store_read_holds"}, eachKey(`SELECT auth_identity_id, holder FROM auth_store_read_holds`, "ss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetAuthStoreReadHold(ctx, domain.AuthIdentityID(k.s[0]), domain.InvocationID(k.s[1])))
		})},
	{"codex reenrollment", []string{"codex_reenrollment_operations"}, eachKey(`SELECT auth_identity_id, lease_fence FROM codex_reenrollment_operations`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetCodexReenrollmentJournal(ctx, domain.AuthIdentityID(k.s[0]), k.n[0]))
		})},
	{"codex reenrollment recovery transition", []string{"codex_reenrollment_recovery_transitions"}, eachKey(`SELECT DISTINCT auth_identity_id FROM codex_reenrollment_recovery_transitions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.LatestCodexReenrollmentRecoveryTransition(ctx, domain.AuthIdentityID(k.s[0])))
		})},
	{"usage pool", []string{"usage_pools"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		pools, err := tx.ListUsagePools(ctx)
		if err != nil {
			return err
		}
		for _, pool := range pools {
			if err := discard(tx.GetUsagePool(ctx, pool.ID)); err != nil {
				return err
			}
		}
		return nil
	})},
	{"pool usage observation", []string{"pool_usage_observations"}, decodePoolUsageObservationRows},
	{"usage observation", []string{"usage_observations"}, decodeUsageObservationRows},
	{"mint audit", []string{"publish_mint_audits"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.ListMintAudits(ctx))
	})},
	{"installation mint audit", []string{"publish_installation_mint_audits"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.ListInstallationMintAudits(ctx))
	})},
	{"installation mint strike", []string{"publish_installation_mint_strikes"}, eachKey(`SELECT DISTINCT installation_id FROM publish_installation_mint_strikes`, "n",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.InstallationMintStrikes(ctx, k.n[0]))
		})},

	{"adapter conformance", []string{"adapter_conformance_records"}, eachKey(`SELECT DISTINCT adapter_digest, runner_class, launch_stage FROM adapter_conformance_records`, "sss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			var launch *domain.StageName
			if k.s[2] != "" {
				stage := domain.StageName(k.s[2])
				launch = &stage
			}
			return discard2(tx.LatestAdapterConformance(ctx, domain.Digest(k.s[0]), domain.RunnerBackendClass(k.s[1]), launch))
		})},
	{"backend conformance", []string{"backend_conformance_records"}, eachKey(`SELECT DISTINCT host_id, backend FROM backend_conformance_records`, "ss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.LatestBackendConformance(ctx, domain.ExecutionHostID(k.s[0]), domain.RunnerBackendClass(k.s[1])))
		})},
	{"trust profile", []string{"trust_profiles"}, eachKey(`SELECT profile_digest FROM trust_profiles`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetTrustProfile(ctx, domain.Digest(k.s[0])))
		})},
	{"trust profile activation", []string{"trust_profile_activations"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		inspections, err := tx.InspectLatestTrustProfiles(ctx)
		if err != nil {
			return err
		}
		for _, inspection := range inspections {
			if inspection.ReconstructionError != nil {
				return inspection.ReconstructionError
			}
		}
		return nil
	})},
	{"workflow audit", []string{"workflow_audits"}, eachKey(`SELECT id FROM workflow_audits`, "n",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetWorkflowAudit(ctx, k.n[0]))
		})},
	{"workflow audit evidence", []string{"workflow_audit_evidence"}, eachKey(`SELECT repo, workflow_audit_digest FROM workflow_audit_evidence`, "ss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.WorkflowAuditEvidence(ctx, k.s[0], domain.Digest(k.s[1])))
		})},
	{"candidate authorization", []string{"candidate_authorizations"}, eachKey(`SELECT id FROM candidate_authorizations`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetCandidateAuthorization(ctx, domain.Digest(k.s[0])))
		})},
	{"shadow review configuration approval", []string{"shadow_review_configuration_approvals"}, eachKey(`SELECT approval_digest FROM shadow_review_configuration_approvals`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetShadowReviewConfigurationApproval(ctx, domain.Digest(k.s[0])))
		})},
	{"shadow review configuration activation", []string{"shadow_review_configuration_activations"}, eachKey(`SELECT DISTINCT repo, source FROM shadow_review_configuration_activations`, "ss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			inspection, err := tx.InspectCurrentShadowReviewConfigurationApproval(ctx, k.s[0], domain.ShadowReviewSource(k.s[1]))
			if err != nil {
				return err
			}
			return inspection.ReconstructionError
		})},
	{"check proof", []string{"check_proofs"}, eachKey(`SELECT digest FROM check_proofs`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return tx.decodeStoredCheckProof(ctx, domain.Digest(k.s[0]))
		})},
	{"requirement resolution", []string{"requirement_resolutions"}, eachKey(`SELECT digest FROM requirement_resolutions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetRequirementResolution(ctx, domain.Digest(k.s[0])))
		})},
	{"degraded waiver", []string{"degraded_waivers"}, eachKey(`SELECT waiver_id FROM degraded_waivers`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetValidatedDegradedWaiver(ctx, domain.WaiverID(k.s[0])))
		})},
	{"waiver lifecycle event", []string{"waiver_lifecycle_events"}, eachKey(`SELECT waiver_id, sequence FROM waiver_lifecycle_events`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.getWaiverLifecycleEvent(ctx, domain.WaiverID(k.s[0]), uint64(k.n[0])))
		})},

	{"project image", []string{"project_images"}, eachKey(`SELECT id FROM project_images`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetProjectImage(ctx, domain.Digest(k.s[0])))
		})},
	{"admitted image pointer", []string{"admitted_image_pointers"}, eachKey(`SELECT repository_id, harness FROM admitted_image_pointers`, "ns",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard3(tx.GetAdmittedImagePointer(ctx, k.n[0], domain.HarnessClientKind(k.s[0])))
		})},
	{"admitted agent base", []string{"admitted_agent_bases"}, eachKey(`SELECT id FROM admitted_agent_bases`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetAdmittedAgentBase(ctx, domain.Digest(k.s[0])))
		})},
	{"admitted agent base pointer", []string{"admitted_agent_base_pointers"}, eachKey(`SELECT harness FROM admitted_agent_base_pointers`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard3(tx.GetAdmittedAgentBasePointer(ctx, domain.HarnessClientKind(k.s[0])))
		})},
	{"image upkeep refusal", []string{"image_upkeep_refusals"}, eachKey(`SELECT id FROM image_upkeep_refusals`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetImageUpkeepRefusal(ctx, domain.Digest(k.s[0])))
		})},
	{"image policy adoption", []string{"image_policy_adoptions"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.imagePolicyAdoptions(ctx))
	})},

	{"repository tip observation", []string{"repository_tip_observations"}, eachKey(`SELECT repository_id FROM repository_tip_observations`, "n",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.GetRepositoryTipObservation(ctx, k.n[0]))
		})},
	{"issue state fact", []string{"issue_state_facts"}, eachKey(`SELECT DISTINCT repository_id, issue_number FROM issue_state_facts`, "nn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ListIssueStateFacts(ctx, k.n[0], int(k.n[1])))
		})},
	{"pull merge fact", []string{"pull_merge_facts"}, eachKey(`SELECT DISTINCT repository_id, pr_number FROM pull_merge_facts`, "nn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ListPullMergeFacts(ctx, k.n[0], int(k.n[1])))
		})},
	{"native review observation", []string{"native_review_observations"}, eachKey(`SELECT DISTINCT repository_id, pr_number FROM native_review_observations`, "nn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ListNativeReviewObservations(ctx, k.n[0], int(k.n[1])))
		})},
	{"intake occurrence", []string{"intake_occurrences"}, eachKey(`SELECT repository_id, issue_number, label, ordinal FROM intake_occurrences`, "nnsn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetIntakeOccurrence(ctx, k.n[0], int(k.n[1]), k.s[0], int(k.n[2])))
		})},

	{"schedule", []string{"schedules"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		schedules, err := tx.ListSchedules(ctx)
		if err != nil {
			return err
		}
		for _, schedule := range schedules {
			if err := discard2(tx.GetScheduleSnapshot(ctx, schedule.Value.ID)); err != nil {
				return err
			}
		}
		return nil
	})},
	{"schedule timer", []string{"schedule_timers"}, eachKey(`SELECT schedule_id FROM schedule_timers`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			_, _, _, err := tx.GetScheduleTimer(ctx, domain.ScheduleID(k.s[0]))
			return err
		})},
	{"schedule occurrence", []string{"schedule_occurrences"}, eachKey(`SELECT schedule_id, generation, nominal_fire_at FROM schedule_occurrences`, "snn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetScheduleOccurrence(ctx, domain.ScheduleID(k.s[0]), k.n[0], time.Unix(0, k.n[1]).UTC()))
		})},

	{"task", []string{"tasks", "task_lifecycle_facts"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		tasks, err := tx.ListTasks(ctx)
		if err != nil {
			return err
		}
		for _, task := range tasks {
			if err := discard(tx.GetTaskSnapshot(ctx, task.Value.ID)); err != nil {
				return err
			}
		}
		return nil
	})},
	{"task intake key", []string{"task_intake_keys"}, eachKey(`SELECT project_id, intake_key FROM task_intake_keys`, "ss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetTaskByIntakeKey(ctx, domain.ProjectID(k.s[0]), k.s[1]))
		})},
	{"task attachment", []string{"task_attachments"}, eachKey(`SELECT DISTINCT task_id FROM task_attachments`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.TaskAttachments(ctx, domain.TaskID(k.s[0])))
		})},
	{"task line", []string{"task_lines"}, eachKey(`SELECT id FROM task_lines`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetTaskLine(ctx, domain.Digest(k.s[0])))
		})},
	{"task line change", []string{"task_line_changes"}, eachKey(`SELECT id FROM task_line_changes`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetTaskLineChange(ctx, domain.Digest(k.s[0])))
		})},
	{"task run", []string{"task_runs"}, eachKey(`SELECT DISTINCT task_id FROM task_runs`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.TaskRunIDs(ctx, domain.TaskID(k.s[0])))
		})},
	{"task triage", []string{"task_triages"}, eachKey(`SELECT task_id FROM task_triages`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.GetTaskTriage(ctx, domain.TaskID(k.s[0])))
		})},
	{"task cancellation", []string{"task_cancellations"}, eachKey(`SELECT request_id FROM task_cancellations`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetTaskCancellation(ctx, k.s[0]))
		})},
	{"task cancellation acknowledgement", []string{"task_cancellation_acknowledgements"}, eachKey(`SELECT request_id, as_of_revision FROM task_cancellation_acknowledgements`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.cancellationAtRevision(ctx, k.s[0], k.n[0]))
		})},
	{"task stop command", []string{"task_stop_commands"}, eachKey(`SELECT command_id FROM task_stop_commands`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.GetStopTaskReceipt(ctx, k.s[0]))
		})},
	{"task complete command", []string{"task_complete_commands"}, eachKey(`SELECT command_id FROM task_complete_commands`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.GetCompleteTaskReceipt(ctx, k.s[0]))
		})},
	{"task delete command", []string{"task_delete_commands"}, eachKey(`SELECT command_id FROM task_delete_commands`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.GetTaskDeleteCommand(ctx, k.s[0]))
		})},
	{"task deletion", []string{"task_deletions"}, eachKey(`SELECT task_id FROM task_deletions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetTaskDeletion(ctx, domain.TaskID(k.s[0])))
		})},
	{"task submission", []string{"task_submission_commands"}, eachKey(`SELECT command_id FROM task_submission_commands`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.GetTaskSubmissionSnapshot(ctx, k.s[0]))
		})},
	{"task workflow closure", []string{"task_workflow_closures"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.ListTaskWorkflowClosures(ctx))
	})},
	{"task attention workflow origin", []string{"task_attention_workflow_origins"}, eachKey(`SELECT item_id FROM task_attention_workflow_origins`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			item, err := tx.GetAttentionItemRecord(ctx, domain.ItemID(k.s[0]))
			if err != nil {
				return err
			}
			return discard(tx.taskAttentionWorkflowRun(ctx, item))
		})},
	{"alternate agent retry", []string{"alternate_agent_retries"}, eachKey(`SELECT id FROM alternate_agent_retries`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetAlternateAgentRetry(ctx, domain.Digest(k.s[0])))
		})},

	{"run", []string{"runs"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		runs, err := tx.ListRuns(ctx)
		if err != nil {
			return err
		}
		for _, run := range runs {
			if err := discard(tx.GetRunSnapshot(ctx, run.Value.ID)); err != nil {
				return err
			}
		}
		return nil
	})},
	{"conversation", []string{"conversations"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		conversations, err := tx.ListConversations(ctx)
		if err != nil {
			return err
		}
		for _, conversation := range conversations {
			if err := discard(tx.GetConversation(ctx, conversation.Value.ID)); err != nil {
				return err
			}
		}
		return nil
	})},
	{"artifact", []string{"artifacts"}, eachKey(`SELECT id FROM artifacts`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetArtifact(ctx, domain.ArtifactID(k.s[0])))
		})},
	{"resolved policy", []string{"resolved_policies"}, eachKey(`SELECT run_id FROM resolved_policies`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetResolvedPolicy(ctx, domain.RunID(k.s[0])))
		})},
	{"run milestone", []string{"run_milestones"}, eachKey(`SELECT DISTINCT run_id FROM run_milestones`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ListRunMilestones(ctx, domain.RunID(k.s[0])))
		})},
	{"run hold", []string{"run_hold_observations"}, eachKey(`SELECT run_id FROM run_hold_observations`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.GetRunHold(ctx, domain.RunID(k.s[0])))
		})},
	{"run hold span", []string{"run_hold_spans"}, eachKey(`SELECT DISTINCT run_id FROM run_hold_spans`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ListRunHoldSpans(ctx, domain.RunID(k.s[0])))
		})},
	{"production attempt", []string{"production_attempts"}, eachKey(`SELECT campaign_id, attempt_number FROM production_attempts`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetProductionAttempt(ctx, domain.CampaignID(k.s[0]), int(k.n[0])))
		})},
	{"work unit declaration", []string{"work_unit_declarations"}, eachKey(`SELECT unit_id FROM work_unit_declarations`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetWorkUnitDeclaration(ctx, domain.WorkUnitID(k.s[0])))
		})},
	{"work unit completion", []string{"work_unit_completions"}, eachKey(`SELECT unit_id FROM work_unit_completions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetWorkUnitCompletion(ctx, domain.WorkUnitID(k.s[0])))
		})},
	{"work unit PR binding", []string{"work_unit_pr_bindings"}, eachKey(`SELECT unit_id FROM work_unit_pr_bindings`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetWorkUnitPRBinding(ctx, domain.WorkUnitID(k.s[0])))
		})},
	{"work unit rebase proof", []string{"work_unit_rebase_proofs"}, eachKey(`SELECT unit_id, proven_head_sha FROM work_unit_rebase_proofs`, "ss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetWorkUnitRebaseProof(ctx, domain.WorkUnitID(k.s[0]), k.s[1]))
		})},

	{"agent invocation", []string{"agent_invocations"}, eachKey(`SELECT id FROM agent_invocations`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetAgentInvocation(ctx, domain.InvocationID(k.s[0])))
		})},
	{"agent claim", []string{"agent_claims"}, eachKey(`SELECT invocation_id FROM agent_claims`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetAgentClaims(ctx, domain.InvocationID(k.s[0])))
		})},
	{"invocation observation", []string{"invocation_observations"}, eachKey(`SELECT DISTINCT run_id FROM invocation_observations`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ListInvocationObservations(ctx, domain.RunID(k.s[0])))
		})},
	{"execution admission", []string{"execution_admissions"}, eachKey(`SELECT invocation_id FROM execution_admissions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetExecutionAdmissionRecord(ctx, domain.InvocationID(k.s[0])))
		})},
	{"superseded execution admission", []string{"superseded_execution_admissions"}, eachKey(`SELECT DISTINCT invocation_id FROM superseded_execution_admissions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ListSupersededExecutionAdmissions(ctx, domain.InvocationID(k.s[0])))
		})},
	{"execution export", []string{"execution_exports"}, eachKey(`SELECT invocation_id FROM execution_exports`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetExecutionExportRecord(ctx, domain.InvocationID(k.s[0])))
		})},
	{"execution outcome", []string{"execution_outcomes"}, eachKey(`SELECT invocation_id FROM execution_outcomes`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetExecutionOutcomeRecord(ctx, domain.InvocationID(k.s[0])))
		})},
	{"export rejection", []string{"export_rejections"}, eachKey(`SELECT invocation_id FROM export_rejections`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetExportRejection(ctx, domain.InvocationID(k.s[0])))
		})},
	{"current import start", []string{"current_import_starts"}, eachKey(`SELECT invocation_id FROM current_import_starts`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetCurrentImportStart(ctx, domain.InvocationID(k.s[0])))
		})},
	{"launch prompt binding", []string{"execution_launch_prompts"}, eachKey(`SELECT invocation_id FROM execution_launch_prompts`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetLaunchPromptBinding(ctx, domain.InvocationID(k.s[0])))
		})},
	{"launch reservation", []string{"launch_reservations"}, eachKey(`SELECT invocation_id FROM launch_reservations`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.getLaunchReservation(ctx, domain.InvocationID(k.s[0])))
		})},
	{"task execution mode", []string{"task_execution_modes"}, eachKey(`SELECT task_id FROM task_execution_modes`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.TaskExecutionMode(ctx, domain.TaskID(k.s[0])))
		})},
	{"project cordoned mode", []string{"project_cordoned_modes"}, eachKey(`SELECT project_id FROM project_cordoned_modes`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.ProjectCordonedMode(ctx, domain.ProjectID(k.s[0])))
		})},
	{"default branch recipe", []string{"default_branch_recipes"}, eachKey(`SELECT DISTINCT repository_id, branch FROM default_branch_recipes`, "ns",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ListDefaultBranchRecipes(ctx, k.n[0], k.s[0]))
		})},
	{"task slot verification", []string{"task_slot_verifications"}, eachKey(`SELECT task_id FROM task_slot_verifications`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.TaskSlotVerification(ctx, domain.TaskID(k.s[0])))
		})},
	{"execution host", []string{"execution_hosts", "execution_host_conditions"}, eachKey(`SELECT id FROM execution_hosts`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ExecutionHost(ctx, domain.ExecutionHostID(k.s[0])))
		})},
	{"control plane", []string{"control_plane"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.ControlPlane(ctx))
	})},
	{"enrolled host", []string{"enrolled_hosts"}, eachKey(`SELECT id FROM enrolled_hosts`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.EnrolledHost(ctx, domain.EnrolledHostID(k.s[0])))
		})},
	{"operator message", []string{"operator_messages"}, eachKey(`SELECT command_id FROM operator_messages`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetOperatorMessage(ctx, k.s[0]))
		})},
	{"launch wait", []string{"launch_waits"}, eachKey(`SELECT invocation_id FROM launch_waits`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.LaunchWaitRefusedAt(ctx, domain.InvocationID(k.s[0])))
		})},
	{"cordoned check admission", []string{"cordoned_check_admissions"}, eachKey(`SELECT invocation_id FROM cordoned_check_admissions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.CordonedCheckAdmission(ctx, domain.InvocationID(k.s[0])))
		})},
	{"verification command", []string{"verification_commands"}, eachKey(`SELECT DISTINCT run_id FROM verification_commands`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ListRunVerificationCommands(ctx, domain.RunID(k.s[0])))
		})},
	{"handoff journal", []string{"handoff_journal_records"}, eachKey(`SELECT run_id FROM handoff_journal_records`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetHandoffJournal(ctx, k.s[0]))
		})},
	{"publication handoff check", []string{"publication_handoff_checks"}, eachKey(`SELECT run_id, publication_id FROM publication_handoff_checks`, "ss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetHandoffCheck(ctx, domain.RunID(k.s[0]), domain.InvocationID(k.s[1])))
		})},
	{"publication authoring", []string{"publication_authorings"}, eachKey(`SELECT content_digest FROM publication_authorings`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetPublicationAuthoring(ctx, domain.Digest(k.s[0])))
		})},

	{"review admission", []string{"review_admissions"}, eachKey(`SELECT invocation_id FROM review_admissions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetReviewAdmission(ctx, domain.InvocationID(k.s[0])))
		})},
	{"review slot release", []string{"review_slot_releases"}, eachKey(`SELECT invocation_id FROM review_slot_releases`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ReviewSlotReleased(ctx, domain.InvocationID(k.s[0])))
		})},
	{"review request", []string{"review_requests"}, eachKey(`SELECT invocation_id FROM review_requests`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetReviewRequest(ctx, domain.InvocationID(k.s[0])))
		})},
	{"review record", []string{"review_records", "review_record_findings"}, eachKey(`SELECT invocation_id FROM review_records`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetReviewRecord(ctx, domain.InvocationID(k.s[0])))
		})},
	{"review failure", []string{"review_failures"}, eachKey(`SELECT invocation_id FROM review_failures`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetReviewFailure(ctx, domain.InvocationID(k.s[0])))
		})},
	{"review retry", []string{"review_retries"}, eachKey(`SELECT run_id FROM review_retries`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetReviewRetry(ctx, domain.RunID(k.s[0])))
		})},
	{"review recovery transition", []string{"review_recovery_transitions"}, eachKey(`SELECT DISTINCT run_id FROM review_recovery_transitions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.LatestReviewRecoveryTransition(ctx, domain.RunID(k.s[0])))
		})},
	{"review configuration recovery transition", []string{"review_configuration_recovery_transitions"}, eachKey(`SELECT DISTINCT run_id FROM review_configuration_recovery_transitions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.LatestReviewConfigurationRecoveryTransition(ctx, domain.RunID(k.s[0])))
		})},
	{"review round diff metrics", []string{"review_round_diff_metrics"}, eachKey(`SELECT run_id, round FROM review_round_diff_metrics`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetReviewRoundDiffMetrics(ctx, domain.RunID(k.s[0]), int(k.n[0])))
		})},
	{"shadow review record", []string{"shadow_review_records", "shadow_review_record_findings"}, eachKey(`SELECT invocation_id FROM shadow_review_records`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetShadowReviewRecord(ctx, domain.InvocationID(k.s[0])))
		})},
	{"classifier accuracy sample", []string{"classifier_accuracy_samples"}, eachKey(`SELECT shadow_invocation_id, finding_id, classification_version FROM classifier_accuracy_samples`, "ssn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.getClassifierAccuracySample(ctx, domain.InvocationID(k.s[0]), domain.FindingID(k.s[1]), int(k.n[0])))
		})},
	{"drift audit", []string{"drift_audits"}, eachKey(`SELECT run_id, round FROM drift_audits`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetDriftAuditForRound(ctx, domain.RunID(k.s[0]), int(k.n[0])))
		})},
	{"duplicate search", []string{"duplicate_searches"}, eachKey(`SELECT adjudication_digest, finding_id FROM duplicate_searches`, "ss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetDuplicateSearch(ctx, domain.Digest(k.s[0]), domain.FindingID(k.s[1])))
		})},
	{"finding", []string{"findings"}, eachKey(`SELECT id FROM findings`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetFinding(ctx, domain.FindingID(k.s[0])))
		})},
	{"classification", []string{"classifications"}, eachKey(`SELECT finding_id, version FROM classifications`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetClassification(ctx, domain.FindingID(k.s[0]), int(k.n[0])))
		})},
	{"finding adjudication", []string{"finding_adjudications"}, eachKey(`SELECT run_id, round, revision FROM finding_adjudications`, "snn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.getFindingAdjudicationRevision(ctx, domain.RunID(k.s[0]), int(k.n[0]), int(k.n[1])))
		})},
	{"finding disposition", []string{"finding_dispositions"}, eachKey(`SELECT finding_id, round FROM finding_dispositions`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetFindingDisposition(ctx, domain.FindingID(k.s[0]), int(k.n[0])))
		})},
	{"external finding disposition", []string{"external_finding_dispositions"}, eachKey(`SELECT finding_id, round FROM external_finding_dispositions`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetExternalFindingDisposition(ctx, domain.FindingID(k.s[0]), int(k.n[0])))
		})},
	{"finding disposition supersession", []string{"finding_disposition_supersessions"}, eachKey(`SELECT finding_id, superseded_round FROM finding_disposition_supersessions`, "sn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetFindingDispositionSupersession(ctx, domain.FindingID(k.s[0]), int(k.n[0])))
		})},
	{"codex review", []string{
		"codex_review_bindings", "codex_review_intents", "codex_review_outcomes",
		"codex_review_requests", "codex_review_workspaces",
	}, inRead(func(ctx context.Context, tx *ReadTx) error {
		for _, table := range []struct {
			query string
			get   func(context.Context, string) (CodexReviewOpaqueRecord, error)
		}{
			{`SELECT run_id FROM codex_review_bindings`, tx.GetCodexReviewBinding},
			{`SELECT run_id FROM codex_review_intents`, tx.GetCodexReviewIntent},
			{`SELECT invocation_id FROM codex_review_outcomes`, tx.GetCodexReviewOutcome},
			{`SELECT invocation_id FROM codex_review_requests`, tx.GetCodexReviewRequest},
			{`SELECT source_run_id FROM codex_review_workspaces`, tx.GetCodexReviewWorkspace},
		} {
			keys, err := tx.storedKeys(ctx, table.query, "s")
			if err != nil {
				return err
			}
			for _, key := range keys {
				if err := discard(table.get(ctx, key.s[0])); err != nil {
					return err
				}
			}
		}
		return nil
	})},

	{"attention item", []string{"attention_items", "attention_item_pr_references", "review_dispute_rows"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		rows, err := tx.ListAttentionItemRows(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Err != nil {
				return row.Err
			}
			if err := discard2(tx.GetAttentionItemSnapshot(ctx, row.ID)); err != nil {
				return err
			}
		}
		keys, err := tx.storedKeys(ctx, `SELECT item_id FROM attention_item_pr_references`, "s")
		if err != nil {
			return err
		}
		for _, key := range keys {
			if err := discard(tx.getAttentionItemPRReference(ctx, domain.ItemID(key.s[0]))); err != nil {
				return err
			}
		}
		return nil
	})},
	{"attention delivery", []string{"attention_deliveries"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.ListAttentionDeliveries(ctx))
	})},
	{"attention item view", []string{"attention_item_views"}, eachKey(`SELECT item_id, decision_surface_digest FROM attention_item_views`, "ss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.GetAttentionItemView(ctx, domain.ItemID(k.s[0]), domain.Digest(k.s[1])))
		})},
	{"decision surface", []string{"attention_decision_surfaces"}, eachKey(`SELECT item_id FROM attention_decision_surfaces`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.DecisionSurface(ctx, domain.ItemID(k.s[0])))
		})},
	{"decision action surface", []string{"decision_action_surfaces"}, eachKey(`SELECT digest FROM decision_action_surfaces`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetDecisionActionSurface(ctx, domain.Digest(k.s[0])))
		})},
	{"recommendation source", []string{"attention_recommendation_sources"}, eachKey(`SELECT DISTINCT item_id FROM attention_recommendation_sources`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ListRecommendationSources(ctx, domain.ItemID(k.s[0])))
		})},
	{"command", []string{"commands"}, eachKey(`SELECT command_id FROM commands`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			_, _, _, err := tx.getStoredCommandSnapshot(ctx, k.s[0])
			return err
		})},
	{"command receipt", []string{"client_command_receipts"}, eachKey(`SELECT command_id FROM client_command_receipts`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.GetCommandReceipt(ctx, k.s[0]))
		})},
	{"ready item PR binding", []string{"ready_item_pr_bindings"}, eachKey(`SELECT item_id FROM ready_item_pr_bindings`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetReadyItemPRBinding(ctx, domain.ItemID(k.s[0])))
		})},
	{"held item PR binding", []string{"held_item_pr_bindings"}, eachKey(`SELECT item_id FROM held_item_pr_bindings`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetHeldItemPRBinding(ctx, domain.ItemID(k.s[0])))
		})},

	{"effect proposal", []string{"effect_proposal_instances"}, eachKey(`SELECT instance_id FROM effect_proposal_instances`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetProposalInstance(ctx, domain.ProposalInstanceID(k.s[0])))
		})},
	{"effect proposal revision", []string{"effect_proposal_revisions"}, eachKey(`SELECT instance_id, content_digest FROM effect_proposal_revisions`, "ss",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			instance, err := tx.GetProposalInstance(ctx, domain.ProposalInstanceID(k.s[0]))
			if err != nil {
				return err
			}
			return discard2(tx.authenticatedProposalRevision(ctx, instance, domain.Digest(k.s[1])))
		})},
	{"effect proposal item", []string{"effect_proposal_items"}, eachKey(`SELECT item_id FROM effect_proposal_items`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard2(tx.ProposalForItem(ctx, domain.ItemID(k.s[0])))
		})},
	{"effect proposal snooze", []string{"effect_proposal_snoozes"}, eachKey(`SELECT DISTINCT i.item_id FROM effect_proposal_snoozes s JOIN effect_proposal_items i ON i.instance_id = s.instance_id`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ProposalSnoozeUntil(ctx, domain.ItemID(k.s[0])))
		})},
	{"effect proposal decision", []string{"effect_proposal_decisions"}, eachKey(`SELECT instance_id FROM effect_proposal_decisions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ProposalDecisionForInstance(ctx, domain.ProposalInstanceID(k.s[0])))
		})},
	{"effect proposal closure approval", []string{"effect_proposal_policy_approvals"}, eachKey(`SELECT instance_id FROM effect_proposal_policy_approvals`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ClosureApprovalForInstance(ctx, domain.ProposalInstanceID(k.s[0])))
		})},
	{"follow-up filing", []string{"follow_up_filing_intents", "follow_up_filing_attempts", "follow_up_filed_issues"}, walkFollowUpFiling},
	{"follow-up filing policy approval", []string{"follow_up_filing_policy_approvals"}, eachKey(`SELECT instance_id FROM follow_up_filing_policy_approvals`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ApprovedFollowUpFiling(ctx, domain.ProposalInstanceID(k.s[0])))
		})},
	{"issue comment", []string{"issue_comment_intents", "issue_comment_attempts", "posted_issue_comments"}, walkIssueComments},
	{"issue comment policy approval", []string{"issue_comment_policy_approvals"}, eachKey(`SELECT instance_id FROM issue_comment_policy_approvals`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ApprovedIssueComment(ctx, domain.ProposalInstanceID(k.s[0])))
		})},
	{"instance settings", []string{"instance_settings_revisions"}, inRead(func(ctx context.Context, tx *ReadTx) error {
		return discard(tx.InstanceSettingsRevisions(ctx))
	})},
	{"project settings", []string{"project_settings_revisions"}, eachKey(`SELECT DISTINCT project_id FROM project_settings_revisions`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.ProjectSettingsRevisions(ctx, domain.ProjectID(k.s[0])))
		})},
	{"project readiness", []string{"project_readiness"}, walkProjectReadiness},
}

func walkProjectReadiness(ctx context.Context, s *Store) error {
	return eachKey(`SELECT project_id, instance_revision, project_revision FROM project_readiness`, "snn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			var settings *domain.SettingsRevisions
			if k.n[0] != 0 || k.n[1] != 0 {
				settings = &domain.SettingsRevisions{Instance: int(k.n[0]), Project: int(k.n[1])}
			}
			return discard(tx.ProjectReadiness(ctx, domain.ProjectID(k.s[0]), settings))
		})(ctx, s)
}

func walkFollowUpFiling(ctx context.Context, s *Store) error {
	intents := eachKey(`SELECT instance_id FROM follow_up_filing_intents`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetFollowUpFilingIntent(ctx, domain.ProposalInstanceID(k.s[0])))
		})
	if err := intents(ctx, s); err != nil {
		return err
	}
	filed := eachKey(`SELECT repository_id, issue_number FROM follow_up_filed_issues`, "nn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.FiledFollowUpIssue(ctx, k.n[0], int(k.n[1])))
		})
	return filed(ctx, s)
}

func walkIssueComments(ctx context.Context, s *Store) error {
	intents := eachKey(`SELECT instance_id FROM issue_comment_intents`, "s",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.GetIssueCommentIntent(ctx, domain.ProposalInstanceID(k.s[0])))
		})
	if err := intents(ctx, s); err != nil {
		return err
	}
	posted := eachKey(`SELECT repository_id, comment_id FROM posted_issue_comments`, "nn",
		func(ctx context.Context, tx *ReadTx, k rowKey) error {
			return discard(tx.PostedIssueComment(ctx, k.n[0], k.n[1]))
		})
	return posted(ctx, s)
}
