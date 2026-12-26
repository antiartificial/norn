package main

import (
	"github.com/go-chi/chi/v5"

	"norn/v2/api/config"
	"norn/v2/api/etcdstore"
	"norn/v2/api/githubapp"
	"norn/v2/api/handler"
	"norn/v2/api/internal/containedreview"
	"norn/v2/api/store"
)

// registerEtcdFleetTargetRoutes mounts the Fleet target and fence routes on
// the etcd runtime router (plan.md WP9b, Q6). Scopes are enforced twice: by
// the managed-token middleware here and again inside each handler.
func registerEtcdFleetTargetRoutes(router chi.Router, cfg *config.Config, identities store.IdentityStore, operations *etcdstore.V3OperationStore, fleetGitHub *githubapp.Client) {
	var observer handler.FleetTargetRunObserver
	if fleetGitHub != nil {
		observer = fleetGitHub
	}
	fleetTargets := handler.NewEtcdFleetTargetRoutes(cfg, operations, observer)
	targetRead := etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead)
	targetRegister := etcdManagedTokenAuth(cfg, identities, handler.ScopePlatformOperate)
	targetAdmin := etcdManagedTokenAuth(cfg, identities, handler.ScopeAdmin)
	router.With(targetRegister).Post("/api/v1/fleet/targets", fleetTargets.Register)
	if cfg != nil && cfg.FleetTargetRegistrationActorEnabled {
		router.With(targetRegister).Get("/api/v1/fleet/target-registration-actor", fleetTargets.RegistrationActor)
	}
	router.With(targetRead).Get("/api/v1/fleet/targets", handler.FleetTargetList(operations))
	router.With(targetAdmin).Post("/api/v1/fleet/targets/abandon-plan", fleetTargets.AbandonPlan)
	router.With(targetRead).Get("/api/v1/fleet/targets/{targetID}", fleetTargets.Get)
	router.With(targetRead).Get("/api/v1/fleet/lifecycle/operations", handler.FleetLifecycleList(operations))
	router.With(targetRead).Get("/api/v1/fleet/lifecycle/operations/{operationID}", handler.FleetLifecycleRead(operations))
	router.With(targetRead).Get("/api/v1/fleet/lifecycle/operations/{operationID}/reservation", handler.FleetLifecycleReservationRead(operations))
	if cfg != nil && cfg.FleetLifecycleRequestActorEnabled {
		router.With(targetRegister).Get("/api/v1/fleet/lifecycle/request-actor", handler.FleetLifecycleRequestActor())
	}
	router.With(targetRegister).Post("/api/v1/fleet/lifecycle/requests", handler.FleetLifecycleRequest(operations))
	if cfg != nil && cfg.FleetLifecyclePlanVerifierEnabled && cfg.FleetLifecycleTopologyDraftEnabled && cfg.FleetGitHubRepository == "antiartificial/norn-fleet" {
		path := "/api/v1/fleet/lifecycle/operations/{operationID}/topology-drafts/{draftID}"
		reader := etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead, handler.ScopeFleetLifecycleTopologyDraftVerify)
		verifier := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetLifecycleTopologyDraftVerify)
		router.With(reader).Get(path, handler.LifecycleTopologyDraft(operations))
		router.With(verifier).Post(path, handler.LifecycleTopologyDraft(operations))
		requestPath := "/api/v1/fleet/lifecycle/operations/{operationID}/topology-draft-requests/{draftID}"
		router.With(reader).Get("/api/v1/fleet/lifecycle/operations/{operationID}/topology-draft-requests", handler.LifecycleTopologyDirectory(operations))
		router.With(reader).Get(requestPath, handler.LifecycleTopologyRequest(operations))
		router.With(targetRegister).Post(requestPath, handler.LifecycleTopologyRequest(operations))
		diagnosticPath := requestPath + "/diagnostic"
		router.With(reader).Get(diagnosticPath, handler.LifecycleTopologyDraftDiagnostic(operations))
		router.With(verifier).Post(diagnosticPath, handler.LifecycleTopologyDraftDiagnostic(operations))
		router.With(verifier).Get("/api/v1/fleet/lifecycle/topology-draft-requests", handler.LifecycleTopologyRequestQueue(operations))
		pollPath := "/api/v1/fleet/lifecycle/topology-draft-controller/poll"
		router.With(targetRead).Get(pollPath, handler.FleetLifecycleTopologyControllerPoll(operations))
		router.With(verifier).Post(pollPath, handler.FleetLifecycleTopologyControllerPoll(operations))
		if cfg.FleetLifecycleDraftRevisionEnabled {
			revisionPath := path + "/successors/{successorID}/revision-report"
			revisionReader := etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead, handler.ScopeFleetLifecycleDraftRevisionVerify)
			revisionVerifier := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetLifecycleDraftRevisionVerify)
			router.With(revisionReader).Get(revisionPath, handler.LifecycleDraftRevision(operations))
			router.With(revisionVerifier).Post(revisionPath, handler.LifecycleDraftRevision(operations))
			requestPath := path + "/successors/{successorID}/revision-request"
			router.With(revisionReader).Get(requestPath, handler.LifecycleDraftRevisionRequest(operations))
			router.With(targetRegister).Post(requestPath, handler.LifecycleDraftRevisionRequest(operations))
			router.With(revisionVerifier).Get("/api/v1/fleet/lifecycle/draft-revision-requests", handler.LifecycleDraftRevisionQueue(operations))
			pollPath := "/api/v1/fleet/lifecycle/draft-revision-controller/poll"
			router.With(targetRead).Get(pollPath, handler.FleetLifecycleDraftRevisionControllerPoll(operations))
			router.With(revisionVerifier).Post(pollPath, handler.FleetLifecycleDraftRevisionControllerPoll(operations))
		}
	}
	if cfg != nil && cfg.FleetLifecyclePlanVerifierEnabled && cfg.FleetGitHubRepository == "antiartificial/norn-fleet" {
		if cfg.FleetLifecyclePlanLauncherEnabled {
			router.With(targetRegister).Post("/api/v1/fleet/lifecycle/operations/{operationID}/plan-launch", handler.FleetLifecyclePlanLaunch(operations, false))
			launcher := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetLifecyclePlanLaunch)
			router.With(launcher).Get("/api/v1/fleet/lifecycle/plan-launches", handler.FleetLifecyclePlanLaunchQueue(operations))
			router.With(launcher).Post("/api/v1/fleet/lifecycle/operations/{operationID}/plan-launch/claim", handler.FleetLifecyclePlanLaunch(operations, true))
			router.With(launcher).Post("/api/v1/fleet/lifecycle/operations/{operationID}/plan-launch/report", handler.FleetLifecyclePlanLaunchReport(operations))
			correlator := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetLifecyclePlanVerify)
			router.With(correlator).Get("/api/v1/fleet/lifecycle/reported-plan-launches", handler.FleetLifecycleReportedPlanQueue(operations))
			router.With(correlator).Post("/api/v1/fleet/lifecycle/operations/{operationID}/reported-plan-selection", handler.FleetLifecycleReportedPlanSelection(operations))
		}
		router.With(targetRegister).Post("/api/v1/fleet/lifecycle/operations/{operationID}/plan-selection", handler.FleetLifecyclePlanSelection(operations))
		router.With(targetRegister).Post("/api/v1/fleet/lifecycle/operations/{operationID}/plan-verification", handler.FleetLifecyclePlanVerification(operations, false))
		router.With(targetRegister).Post("/api/v1/fleet/lifecycle/operations/{operationID}/plan-verification/retry", handler.FleetLifecyclePlanVerificationRetry(operations))
		if cfg.FleetLifecycleApprovalChallengeEnabled {
			router.With(targetRegister).Post("/api/v1/fleet/lifecycle/operations/{operationID}/approval-challenge", handler.FleetLifecycleApprovalChallenge(operations))

			if cfg.FleetLifecycleApprovalReviewVerifierEnabled {
				router.With(targetRead).Get("/api/v1/fleet/lifecycle/operations/{operationID}/reviewed-reservation", handler.FleetLifecycleReviewedReservationRead(operations))
				router.With(targetRegister).Post("/api/v1/fleet/lifecycle/operations/{operationID}/approval-review-selection", handler.FleetLifecycleApprovalReviewSelection(operations))
				reviewer := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetLifecycleApprovalReviewVerify)
				router.With(reviewer).Get("/api/v1/fleet/lifecycle/approval-review-queue", handler.FleetLifecycleApprovalReviewQueue(operations))
				denialPath := "/api/v1/fleet/lifecycle/operations/{operationID}/approval-denial"
				denial := handler.FleetLifecycleApprovalDenial(operations)
				router.With(reviewer).Post(denialPath, denial)
				router.With(reviewer).Get(denialPath, denial)
				reviewPath := "/api/v1/fleet/lifecycle/operations/{operationID}/approval-review"
				router.With(reviewer).Post(reviewPath, handler.FleetLifecycleApprovalReview(operations))
				router.With(reviewer).Get(reviewPath, handler.FleetLifecycleApprovalReview(operations))
				router.With(reviewer).Get(reviewPath+"/{runID}", handler.FleetLifecycleApprovalReview(operations))
				if cfg.FleetLifecycleExecutionVerifierEnabled {
					executionVerifier := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetLifecycleExecutionVerify)
					if cfg.FleetLifecycleExecutionRequestEnabled {
						controllerPoll := "/api/v1/fleet/lifecycle/execution-controller/poll"
						router.With(targetRead).Get(controllerPoll, handler.FleetLifecycleControllerPoll(operations))
						router.With(executionVerifier).Post(controllerPoll, handler.FleetLifecycleControllerPoll(operations))
						router.With(targetRegister).Post("/api/v1/fleet/lifecycle/operations/{operationID}/execution-request", handler.FleetLifecycleExecutionRequest(operations, false))
						if cfg.FleetLifecycleExecutionClaimRetirementEnabled {
							router.With(targetRegister).Post("/api/v1/fleet/lifecycle/operations/{operationID}/execution-request/retire-claim", handler.FleetLifecycleRetireClaim(operations))
						}
						if cfg.FleetLifecycleExecutionWithdrawalEnabled {
							router.With(targetRegister).Post("/api/v1/fleet/lifecycle/operations/{operationID}/execution-request/withdraw", handler.FleetLifecycleExecutionWithdrawal(operations))
						}
						router.With(executionVerifier).Get("/api/v1/fleet/lifecycle/execution-requests", handler.FleetLifecycleExecutionQueue(operations))
						router.With(executionVerifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/execution-request/claim", handler.FleetLifecycleExecutionRequest(operations, true))
						router.With(executionVerifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/execution-request/preflight", handler.FleetLifecycleExecutionPreflight(operations, cfg.FleetLifecycleProtectionDetailsEnabled))
						router.With(executionVerifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/execution-request/dispatch", handler.FleetLifecycleExecutionDispatch(operations))
						router.With(executionVerifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/execution-request/returned", handler.FleetLifecycleExecutionReturned(operations))
					}
					router.With(executionVerifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/reviewed-reservation", handler.FleetLifecycleReviewedReservationAcquire(operations))
					admissionPath := "/api/v1/fleet/lifecycle/operations/{operationID}/reviewed-backend-admission"
					router.With(executionVerifier).Post(admissionPath, handler.FleetLifecycleBackendAdmission(operations))
					router.With(executionVerifier).Get(admissionPath, handler.FleetLifecycleBackendAdmission(operations))
					startPath := "/api/v1/fleet/lifecycle/operations/{operationID}/reviewed-execution-start"
					router.With(executionVerifier).Post(startPath, handler.FleetLifecycleExecutionStart(operations))
					router.With(executionVerifier).Get(startPath, handler.FleetLifecycleExecutionStart(operations))
					if cfg.FleetLifecycleTerminalVerifierEnabled {
						terminalVerifier := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetLifecycleTerminalVerify)
						router.With(terminalVerifier).Get("/api/v1/fleet/lifecycle/terminal-queue", handler.FleetLifecycleTerminalQueue(operations))
						router.With(terminalVerifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/terminal-diagnostic", handler.FleetLifecycleTerminalDiagnostic(operations))
						terminalPath := "/api/v1/fleet/lifecycle/operations/{operationID}/reviewed-scoped-terminal"
						router.With(terminalVerifier).Get("/api/v1/fleet/lifecycle/operations/{operationID}/reviewed-start-for-terminal", handler.FleetLifecycleTerminalStartRead(operations))
						router.With(terminalVerifier).Get(terminalPath, handler.FleetLifecycleScopedTerminal(operations))
						router.With(terminalVerifier).Post(terminalPath, handler.FleetLifecycleScopedTerminal(operations))
						if cfg.FleetLifecycleWorkloadPinsValid() {
							workloadVerifier := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetLifecycleWorkloadVerify)
							workloadPath := "/api/v1/fleet/lifecycle/operations/{operationID}/workload-observation"
							workloadHandler := handler.FleetLifecycleWorkloadObservation(operations, cfg.FleetLifecycleWorkloadTargetID, cfg.FleetLifecycleWorkloadContractSHA256)
							router.With(workloadVerifier).Get(workloadPath, workloadHandler)
							router.With(workloadVerifier).Post(workloadPath, workloadHandler)
						}
					}
				}
			}
		}
		verifier := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetLifecyclePlanVerify)
		router.With(verifier).Get("/api/v1/fleet/lifecycle/plan-verifications", handler.FleetLifecyclePlanVerificationQueue(operations))
		router.With(verifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/plan-verification/claim", handler.FleetLifecyclePlanVerification(operations, true))
		router.With(verifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/plan-verification/diagnostic", handler.FleetLifecyclePlanVerificationDiagnostic(operations, cfg.FleetLifecycleStateReviewDiagnosticEnabled, cfg.FleetLifecyclePlanInputDiagnosticEnabled))
		path := "/api/v1/fleet/lifecycle/operations/{operationID}/verified-plan"
		router.With(verifier).Post(path, handler.LifecyclePlan(operations))
		router.With(verifier).Get(path, handler.LifecyclePlan(operations))
	}
	if cfg != nil && cfg.FleetExternalRemovalStageControllerEnabled && cfg.FleetExternalRemovalVerifierEnabled && cfg.FleetGitHubRepository == "antiartificial/norn-fleet" {
		router.With(targetRegister).Post("/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-stages/{stage}", handler.ExternalRemovalStageRequest(operations, cfg.FleetExternalRemovalRefreshInputEnabled))
	}
	router.With(targetRead).Get("/api/v1/fleet/targets/{targetID}/fence", fleetTargets.Fence)
	router.With(targetAdmin).Post("/api/v1/fleet/targets/{targetID}/fence/release", fleetTargets.Release)
}

func registerContainedReviewRoutes(router chi.Router, cfg *config.Config, identities store.IdentityStore, operations *etcdstore.V3OperationStore) {
	if cfg == nil || !cfg.EnvironmentExplicit || cfg.Environment != "development" || !cfg.FleetLifecyclePlanVerifierEnabled || !cfg.FleetLifecycleApprovalChallengeEnabled {
		return
	}
	targetRead := etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead)
	targetRegister := etcdManagedTokenAuth(cfg, identities, handler.ScopePlatformOperate)
	if cfg.Profile == "development" && cfg.FleetContainedReviewVerifierEnabled && containedreview.ValidPin(cfg.FleetContainedReviewPublicKey) {
		scoped := operations.WithContainedReviewPin(cfg.FleetContainedReviewPublicKey)
		verifier := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetContainedReviewVerify)
		const prefix = "/api/v1/fleet/lifecycle/contained"
		router.With(verifier).Get(prefix+"/approval-review-queue", handler.FleetContainedReviewQueue(scoped))
		const base = prefix + "/operations/{operationID}"
		router.With(targetRead).Get(base+"/start-history", handler.FleetContainedStartHistory(scoped))
		router.With(targetRegister).Post(base+"/approval-review-selection", handler.FleetContainedReviewSelection(scoped))
		approval := handler.FleetContainedApprovalReview(scoped)
		denial := handler.FleetContainedApprovalDenial(scoped)
		router.With(verifier).Get(base+"/approval-review", approval)
		router.With(verifier).Get(base+"/approval-review/{runID}", approval)
		router.With(verifier).Post(base+"/approval-review", approval)
		router.With(verifier).Get(base+"/approval-denial", denial)
		router.With(verifier).Post(base+"/publish-approval", handler.FleetContainedPublication(scoped, false))
		router.With(verifier).Post(base+"/publish-denial", handler.FleetContainedPublication(scoped, true))
		router.With(verifier).Post(base+"/approval-denial", denial)
	}
}
