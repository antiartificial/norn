package main

import (
	"github.com/go-chi/chi/v5"
	"norn/v2/api/config"
	"norn/v2/api/handler"
	"norn/v2/api/store"
)

func registerEtcdExternalRemovalMarkerRoutes(router chi.Router, cfg *config.Config, identities store.IdentityStore, state handler.ExternalRemovalMarkerRequestStore) {
	if cfg == nil || !cfg.FleetExternalRemovalMarkerRequestEnabled || !cfg.FleetExternalRemovalVerifierEnabled ||
		!cfg.FleetExternalRemovalTerminalVerifierEnabled || cfg.FleetGitHubRepository != "antiartificial/norn-fleet" {
		return
	}
	path := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-marker-requests"
	router.With(etcdManagedTokenAuth(cfg, identities, handler.ScopePlatformOperate)).Post(path, handler.ExternalRemovalMarkerRequest(state))
	router.With(etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead)).Get(path+"/{candidateID}", handler.ExternalRemovalMarkerRequest(state))
	review, _ := state.(handler.ExternalRemovalMarkerReviewStore)
	reviewPath := path + "/{candidateID}/review"
	router.With(etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetExternalRemovalVerify)).Post(reviewPath, handler.ExternalRemovalMarkerReview(review))
	router.With(etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead)).Get(reviewPath, handler.ExternalRemovalMarkerReview(review))
	challenge, _ := state.(handler.ExternalRemovalMarkerChallengeStore)
	challengePath := path + "/{candidateID}/approval-challenge"
	router.With(etcdManagedTokenAuth(cfg, identities, handler.ScopePlatformOperate)).Post(challengePath, handler.ExternalRemovalMarkerChallenge(challenge))
	router.With(etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead)).Get(challengePath, handler.ExternalRemovalMarkerChallenge(challenge))
	if cfg.FleetLifecycleApprovalReviewVerifierEnabled {
		approval, _ := state.(handler.ExternalRemovalMarkerApprovalStore)
		selectionPath := path + "/{candidateID}/review-selection"
		observationPath := path + "/{candidateID}/review-observation"
		reader := etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead, handler.ScopeFleetLifecycleApprovalReviewVerify)
		verifier := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetLifecycleApprovalReviewVerify)
		queue, _ := state.(handler.ExternalRemovalMarkerApprovalQueueStore)
		router.With(verifier).Get("/api/v1/fleet/external-removal/marker-approval-review-queue", handler.ExternalRemovalMarkerApprovalQueue(queue))
		router.With(etcdManagedTokenAuth(cfg, identities, handler.ScopePlatformOperate)).Post(selectionPath, handler.ExternalRemovalMarkerReviewSelection(approval))
		router.With(reader).Get(selectionPath, handler.ExternalRemovalMarkerReviewSelection(approval))
		router.With(verifier).Post(observationPath, handler.ExternalRemovalMarkerApproval(approval))
		router.With(reader).Get(observationPath, handler.ExternalRemovalMarkerApproval(approval))
		router.With(reader).Get(observationPath+"/{runID}", handler.ExternalRemovalMarkerApproval(approval))
	}
}

func registerEtcdExternalRemovalExecutionRoutes(router chi.Router, cfg *config.Config, identities store.IdentityStore, state handler.ExternalRemovalExecutionStore) {
	if cfg == nil || !cfg.FleetExternalRemovalExecutionEnabled || !cfg.FleetExternalRemovalVerifierEnabled || cfg.FleetGitHubRepository != "antiartificial/norn-fleet" {
		return
	}
	operator := etcdManagedTokenAuth(cfg, identities, handler.ScopePlatformOperate)
	reader := etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead)
	dispatchReader := etcdManagedTokenAuth(cfg, identities, handler.ScopeAPIRead, handler.ScopeFleetExternalRemovalVerify)
	verifier := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetExternalRemovalVerify)
	request := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-execution-request"
	dispatch := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-execution-dispatch"
	router.With(verifier).Get("/api/v1/fleet/external-removal/execution-queue", handler.ExternalRemovalExecutionQueue(state))
	router.With(operator).Post(request, handler.ExternalRemovalExecution(state, false))
	if cfg.FleetExternalRemovalExecutionWithdrawalEnabled {
		withdrawal, _ := state.(handler.ExternalRemovalExecutionWithdrawalStore)
		router.With(operator).Post(request+"/withdraw", handler.ExternalRemovalExecutionWithdrawal(withdrawal))
	}
	router.With(reader).Get(request, handler.ExternalRemovalExecution(state, false))
	router.With(verifier).Post(dispatch, handler.ExternalRemovalExecution(state, true))
	router.With(verifier).Post(request+"/preflight", handler.ExternalRemovalExecutionPreflight(state))
	router.With(dispatchReader).Get(dispatch, handler.ExternalRemovalExecution(state, true))
}

func registerEtcdExternalRemovalVerifierRoutes(router chi.Router, cfg *config.Config, identities store.IdentityStore, state interface {
	handler.ExternalRemovalStartStore
	handler.ExternalRemovalPlanStore
	handler.ExternalRemovalApprovalStore
	handler.ExternalRemovalApprovalRequestStore
	handler.ExternalRemovalAdmissionStore
	handler.ExternalRemovalStageStore
	handler.ExternalRemovalReservationStore
}) {
	if cfg == nil || !cfg.FleetExternalRemovalVerifierEnabled || cfg.FleetGitHubRepository != "antiartificial/norn-fleet" {
		return
	}
	verifier := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetExternalRemovalVerify)
	path := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-start"
	router.With(verifier).Post(path, handler.ExternalRemovalStart(state))
	router.With(verifier).Get(path, handler.ExternalRemovalStart(state))
	planPath := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-plan"
	router.With(verifier).Post(planPath, handler.ExternalRemovalPlan(state))
	router.With(verifier).Get(planPath, handler.ExternalRemovalPlan(state))
	approvalPath := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-approval"
	router.With(verifier).Post(approvalPath, handler.ExternalRemovalApproval(state))
	router.With(verifier).Get(approvalPath, handler.ExternalRemovalApproval(state))
	requestPath := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-approval-request"
	router.With(verifier).Post(requestPath, handler.ExternalRemovalApprovalRequest(state))
	router.With(verifier).Get(requestPath, handler.ExternalRemovalApprovalRequest(state))
	admissionPath := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-admission"
	router.With(verifier).Post(admissionPath, handler.ExternalRemovalAdmission(state))
	router.With(verifier).Get(admissionPath, handler.ExternalRemovalAdmission(state))
	reservationPath := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-reservation"
	router.With(verifier).Post(reservationPath, handler.ExternalRemovalReservation(state))
	router.With(verifier).Get(reservationPath, handler.ExternalRemovalReservation(state))
	if cfg.FleetExternalRemovalStageControllerEnabled {
		router.With(verifier).Get("/api/v1/fleet/external-removal/stage-queue", handler.ExternalRemovalStageQueue(state))
		router.With(verifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-stages/{stage}/claim", handler.ExternalRemovalStageClaim(state, cfg.FleetExternalRemovalRefreshInputEnabled))
		router.With(verifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-stages/{stage}/observation", handler.ExternalRemovalStageObservation(state, cfg.FleetExternalRemovalRefreshInputEnabled))
		router.With(verifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-stages/{stage}/progress", handler.ExternalRemovalStageProgress(state))
		router.With(verifier).Post("/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-stages/{stage}/wait-observation", handler.ExternalRemovalStageWait(state, cfg.FleetExternalRemovalRefreshInputEnabled))
	}
}

func registerEtcdExternalRemovalTerminalRoutes(router chi.Router, cfg *config.Config, identities store.IdentityStore, state interface {
	handler.ExternalRemovalTerminalStore
	handler.ExternalRemovalBackendStore
}) {
	if cfg == nil || !cfg.FleetExternalRemovalTerminalVerifierEnabled || cfg.FleetGitHubRepository != "antiartificial/norn-fleet" {
		return
	}
	verifier := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetExternalRemovalTerminalVerify)
	path := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-terminal"
	router.With(verifier).Post(path, handler.ExternalRemovalTerminal(state))
	router.With(verifier).Get(path, handler.ExternalRemovalTerminal(state))
	backendPath := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-backend"
	router.With(verifier).Post(backendPath, handler.ExternalRemovalBackend(state))
	router.With(verifier).Get(backendPath, handler.ExternalRemovalBackend(state))
}

func registerEtcdExternalRemovalInspectorRoutes(router chi.Router, cfg *config.Config, identities store.IdentityStore, state interface {
	handler.ExternalRemovalReleasePreflightStore
	handler.ExternalRemovalInspectionStore
}) {
	if cfg == nil || !cfg.FleetExternalRemovalInspectorEnabled || cfg.FleetGitHubRepository != "antiartificial/norn-fleet" {
		return
	}
	inspector := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetExternalRemovalInspect)
	path := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-release-preflight"
	router.With(inspector).Post(path, handler.ExternalRemovalReleasePreflight(state))
	router.With(inspector).Get(path, handler.ExternalRemovalReleasePreflight(state))
	router.With(inspector).Get(path+"/{attemptID}", handler.ExternalRemovalReleasePreflight(state))
	if cfg.FleetExternalRemovalCatalogIntentEnabled {
		catalog, _ := state.(handler.ExternalRemovalCatalogIntentStore)
		catalogPath := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-catalog-intent"
		router.With(inspector).Post(catalogPath, handler.ExternalRemovalCatalogIntent(catalog))
		router.With(inspector).Get(catalogPath, handler.ExternalRemovalCatalogIntent(catalog))
	}
	if cfg.FleetExternalRemovalHandoffObservationEnabled {
		handoff, _ := state.(handler.ExternalRemovalHandoffObservationStore)
		handoffPath := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-handoff-observation"
		router.With(inspector).Post(handoffPath, handler.ExternalRemovalHandoffObservation(handoff))
		router.With(inspector).Get(handoffPath, handler.ExternalRemovalHandoffObservation(handoff))
	}
	operator := etcdManagedTokenAuth(cfg, identities, handler.ScopePlatformOperate)
	requestPath := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-inspection"
	router.With(operator).Post(requestPath, handler.ExternalRemovalInspectionRequest(state))
	router.With(inspector).Get("/api/v1/fleet/external-removal/inspection-queue", handler.ExternalRemovalInspectionQueue(state))
	router.With(inspector).Post(requestPath+"/{attemptID}/claim", handler.ExternalRemovalInspectionClaim(state))
	router.With(inspector).Post(requestPath+"/{attemptID}/failure", handler.ExternalRemovalInspectionFailure(state))
}

func registerEtcdExternalRemovalInterruptionInspectorRoutes(router chi.Router, cfg *config.Config, identities store.IdentityStore, state interface {
	handler.ExternalRemovalInterruptionInspectionStore
	handler.ExternalRemovalInterruptionObservationStore
}) {
	if cfg == nil || !cfg.FleetExternalRemovalInterruptionInspectorEnabled || !cfg.FleetExternalRemovalVerifierEnabled || cfg.FleetGitHubRepository != "antiartificial/norn-fleet" {
		return
	}
	inspector := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetExternalRemovalInspect)
	operator := etcdManagedTokenAuth(cfg, identities, handler.ScopePlatformOperate)
	path := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-interruption-inspection"
	router.With(operator).Post(path, handler.ExternalRemovalInterruptionInspectionRequest(state))
	router.With(inspector).Get("/api/v1/fleet/external-removal/interruption-inspection-queue", handler.ExternalRemovalInterruptionInspectionQueue(state))
	router.With(inspector).Post(path+"/{attemptID}/claim", handler.ExternalRemovalInterruptionInspectionClaim(state))
	router.With(inspector).Post(path+"/{attemptID}/failure", handler.ExternalRemovalInterruptionInspectionFailure(state))
	observation := "/api/v1/fleet/lifecycle/operations/{operationID}/external-removal-interruption-observation"
	router.With(inspector).Post(observation, handler.ExternalRemovalInterruptionObservation(state))
	router.With(inspector).Get(observation+"/{attemptID}", handler.ExternalRemovalInterruptionObservation(state))
}

func registerEtcdLifecycleInterruptionInspectorRoutes(router chi.Router, cfg *config.Config, identities store.IdentityStore, state interface {
	handler.ReviewedLifecycleInterruptionInspectionStore
	handler.ReviewedLifecycleInterruptionObservationStore
}) {
	if cfg == nil || !cfg.FleetLifecycleInterruptionInspectorEnabled || !cfg.FleetLifecycleExecutionVerifierEnabled || cfg.FleetGitHubRepository != "antiartificial/norn-fleet" {
		return
	}
	inspector := etcdManagedTokenAuth(cfg, identities, handler.ScopeFleetLifecycleInterruptionInspect)
	operator := etcdManagedTokenAuth(cfg, identities, handler.ScopePlatformOperate)
	path := "/api/v1/fleet/lifecycle/operations/{operationID}/interruption-inspection"
	router.With(operator).Post(path, handler.ReviewedLifecycleInterruptionInspectionRequest(state))
	router.With(inspector).Get("/api/v1/fleet/lifecycle/interruption-inspection-queue", handler.ReviewedLifecycleInterruptionInspectionQueue(state))
	router.With(inspector).Post(path+"/{attemptID}/claim", handler.ReviewedLifecycleInterruptionInspectionClaim(state))
	router.With(inspector).Post(path+"/{attemptID}/failure", handler.ReviewedLifecycleInterruptionInspectionFailure(state))
	observation := "/api/v1/fleet/lifecycle/operations/{operationID}/interruption-observation"
	router.With(inspector).Post(observation, handler.ReviewedLifecycleInterruptionObservation(state))
	router.With(inspector).Get(observation+"/{attemptID}", handler.ReviewedLifecycleInterruptionObservation(state))
}
