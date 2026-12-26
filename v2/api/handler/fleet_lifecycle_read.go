package handler

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"
	"norn/v2/api/etcdstore"
	"norn/v2/api/fleet/operator"
	"norn/v2/api/store"
)

var fleetLifecycleHandoffSHA = regexp.MustCompile(`^[0-9a-f]{64}$`)

type FleetLifecycleReader interface {
	GetFleetLifecycleIntent(context.Context, string) (operator.Operation, error)
	ReadExternalRemovalEffectStart(context.Context, string) (etcdstore.LifecycleEffectStart, error)
	ReadExternalRemovalTerminal(context.Context, string) (etcdstore.ExternalRemovalTerminalReceipt, error)
	ReadExternalRemovalBackend(context.Context, string) (etcdstore.ExternalRemovalBackendObservation, error)
	ReadFleetLifecyclePlanReview(context.Context, string) (operator.PlanReview, error)
	ReadExternalRemovalApproval(context.Context, string) (etcdstore.ExternalRemovalApprovalObservation, error)
	ReadLifecycleReservation(context.Context, string) (etcdstore.LifecycleReservation, error)
}

type fleetLifecycleEffectStartView struct {
	Status          string    `json:"status"`
	RecordedAt      time.Time `json:"recordedAt"`
	FenceGeneration int64     `json:"fenceGeneration"`
	AuthorityEpoch  int64     `json:"authorityEpoch"`
	PreflightSHA256 string    `json:"preflightSha256"`
}

type FleetLifecycleReservationReader interface {
	ReadLifecycleReservation(context.Context, string) (etcdstore.LifecycleReservation, error)
}

// FleetLifecycleReservationRead is a point-in-time read, not an effect grant.
func FleetLifecycleReservationRead(reader FleetLifecycleReservationReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_lifecycle_id", "lifecycle operation ID must be a UUID")
			return
		}
		if reader == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "lifecycle reservation storage is unavailable")
			return
		}
		reservation, err := reader.ReadLifecycleReservation(r.Context(), id)
		if errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusNotFound, "fleet_lifecycle_reservation_not_found", "lifecycle reservation not found")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleReservationConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_lifecycle_reservation_invalid", "lifecycle reservation no longer matches the current authority or fence")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_read_failed", "lifecycle reservation could not be verified")
			return
		}
		preventSensitiveResponseCaching(w)
		writeJSON(w, reservation)
	}
}

// FleetLifecycleRead exposes only persisted intent and plan state. It does not
// offer approval, dispatch, or any provider effect.
func FleetLifecycleRead(store FleetLifecycleReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := requireControlScope(w, r, ScopeAPIRead); !ok {
			return
		}
		id := chi.URLParam(r, "operationID")
		if uuid.Validate(id) != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_lifecycle_id", "lifecycle operation ID must be a UUID")
			return
		}
		if store == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "lifecycle operation storage is unavailable")
			return
		}
		operation, err := store.GetFleetLifecycleIntent(r.Context(), id)
		if errors.Is(err, etcdstore.ErrNotFound) {
			WriteControlProblem(w, r, http.StatusNotFound, "fleet_lifecycle_not_found", "lifecycle operation not found")
			return
		}
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_read_failed", "lifecycle operation could not be read")
			return
		}
		view, err := lifecycleView(r.Context(), store, operation)
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_read_failed", "lifecycle start evidence could not be verified")
			return
		}
		view.Progress = lifecycleProgress(view)
		preventSensitiveResponseCaching(w)
		writeJSON(w, view)
	}
}

type lifecycleMarkerReader interface {
	ReadExternalRemovalEffectStart(context.Context, string) (etcdstore.LifecycleEffectStart, error)
	ReadExternalRemovalTerminal(context.Context, string) (etcdstore.ExternalRemovalTerminalReceipt, error)
	ReadExternalRemovalBackend(context.Context, string) (etcdstore.ExternalRemovalBackendObservation, error)
	ReadFleetLifecyclePlanReview(context.Context, string) (operator.PlanReview, error)
	ReadExternalRemovalApproval(context.Context, string) (etcdstore.ExternalRemovalApprovalObservation, error)
	ReadLifecycleReservation(context.Context, string) (etcdstore.LifecycleReservation, error)
}

type fleetLifecycleTerminalView struct {
	RecordedAt                time.Time                                `json:"recordedAt"`
	PostLineage               string                                   `json:"postLineage"`
	PostSerial                uint64                                   `json:"postSerial"`
	PostVersion               int                                      `json:"postVersion"`
	PostBackendVersionID      string                                   `json:"postBackendVersionId"`
	PostStateSHA256           string                                   `json:"postStateSha256"`
	FirstProviderZeroSHA256   string                                   `json:"firstProviderZeroSha256"`
	SecondProviderZeroSHA256  string                                   `json:"secondProviderZeroSha256"`
	TerminalEvidenceSHA256    string                                   `json:"terminalEvidenceSha256"`
	ReceiptReleasesFence      bool                                     `json:"receiptReleasesFence"`
	ProtectedDestroyPerformed bool                                     `json:"protectedDestroyPerformed"`
	ContractReport            *etcdstore.ExternalRemovalContractReport `json:"contractReport,omitempty"`
}

type fleetLifecycleScopedTerminalView struct {
	RecordedAt             time.Time `json:"recordedAt"`
	PostLineage            string    `json:"postLineage"`
	PostSerial             uint64    `json:"postSerial"`
	PostBackendVersionID   string    `json:"postBackendVersionId"`
	PostStateSHA256        string    `json:"postStateSha256"`
	TerminalEvidenceSHA256 string    `json:"terminalEvidenceSha256"`
	WorkloadReadiness      string    `json:"workloadReadiness"`
	ReleasesFence          bool      `json:"releasesFence"`
}

type fleetLifecycleReservationView struct {
	Status          string     `json:"status"`
	ObservedAt      *time.Time `json:"observedAt,omitempty"`
	FenceGeneration int64      `json:"fenceGeneration,omitempty"`
	AuthorityEpoch  int64      `json:"authorityEpoch,omitempty"`
	AuthorizesApply bool       `json:"authorizesApply"`
}

type fleetLifecycleApprovalView struct {
	RecordedAt          time.Time `json:"recordedAt"`
	ExpiresAt           time.Time `json:"expiresAt"`
	GitHubRunURL        string    `json:"githubRunUrl"`
	OwnerApprovalSHA256 string    `json:"ownerApprovalSha256"`
	GitHubReviewSHA256  string    `json:"githubReviewSha256"`
	Expired             bool      `json:"expired"`
	AuthorizesApply     bool      `json:"authorizesApply"`
}

type fleetLifecycleBackendView struct {
	RecordedAt                    time.Time `json:"recordedAt"`
	JournalCompletedAt            time.Time `json:"journalCompletedAt"`
	WriterGeneration              int64     `json:"writerGeneration"`
	BackendFenceHeldAtObservation bool      `json:"backendFenceHeldAtObservation"`
	ReceiptReleasesFence          bool      `json:"receiptReleasesFence"`
}

// Independently read records must describe the same handoff.
func externalRemovalRequestMatchesAdmission(request etcdstore.ExternalRemovalExecutionRequest, admission etcdstore.ExternalRemovalAdmissionObservation) bool {
	return request.OperationID == admission.OperationID && request.TargetID == admission.TargetID &&
		request.PlanDigest == admission.PlanDigest && request.BindingSHA256 == admission.Evidence.BindingSHA256 &&
		request.WriterGeneration == admission.Evidence.WriterGeneration && request.WriterHolder == admission.Evidence.WriterHolder &&
		!request.RequestedAt.Before(admission.RecordedAt) && !request.AuthorizesApply
}

func externalRemovalDispatchMatchesRequest(dispatch etcdstore.ExternalRemovalExecutionDispatch, request etcdstore.ExternalRemovalExecutionRequest) bool {
	return dispatch.OperationID == request.OperationID && dispatch.TargetID == request.TargetID &&
		dispatch.PlanDigest == request.PlanDigest && dispatch.BindingSHA256 == request.BindingSHA256 &&
		dispatch.WriterGeneration == request.WriterGeneration && dispatch.WriterHolder == request.WriterHolder &&
		!dispatch.RecordedAt.Before(request.RequestedAt) && !dispatch.DeliveryConfirmed && !dispatch.AuthorizesApply
}

type fleetLifecycleAdmissionView struct {
	RecordedAt                    time.Time `json:"recordedAt"`
	JournalAdmittedAt             time.Time `json:"journalAdmittedAt"`
	JournalExpiresAt              time.Time `json:"journalExpiresAt"`
	ObservedAt                    time.Time `json:"observedAt"`
	WriterGeneration              int64     `json:"writerGeneration"`
	BackendFenceHeldAtObservation bool      `json:"backendFenceHeldAtObservation"`
	Expired                       bool      `json:"expired"`
	AuthorizesApply               bool      `json:"authorizesApply"`
}

type fleetLifecycleReleasePreflightView struct {
	AttemptID                     string    `json:"attemptId"`
	VisibleWritableKeyCount       *int      `json:"visibleWritableKeyCount,omitempty"`
	ObservedAt                    time.Time `json:"observedAt"`
	RecordedAt                    time.Time `json:"recordedAt"`
	WriterGeneration              int64     `json:"writerGeneration"`
	ExecutorIsolatedAtObservation bool      `json:"executorIsolatedAtObservation"`
	WriterKeyAbsentAtObservation  bool      `json:"writerKeyAbsentAtObservation"`
	NativeLockAbsentAtObservation bool      `json:"nativeLockAbsentAtObservation"`
	BackendFenceHeldAtObservation bool      `json:"backendFenceHeldAtObservation"`
	TargetFenceHeldAtObservation  bool      `json:"targetFenceHeldAtObservation"`
	CredentialsRevoked            bool      `json:"credentialsRevoked"`
	AuthorizesRelease             bool      `json:"authorizesRelease"`
}

type fleetLifecycleHandoffObservationView struct {
	InspectionAttemptID           string    `json:"inspectionAttemptId"`
	HandoffAttemptID              string    `json:"handoffAttemptId"`
	HandoffIntentSHA256           string    `json:"handoffIntentSha256"`
	ObservedAt                    time.Time `json:"observedAt"`
	RecordedAt                    time.Time `json:"recordedAt"`
	WriterGeneration              int64     `json:"writerGeneration"`
	BackendFenceHeldAtObservation bool      `json:"backendFenceHeldAtObservation"`
	AuthorizesRelease             bool      `json:"authorizesRelease"`
	AuthorizesApply               bool      `json:"authorizesApply"`
}

type fleetLifecycleApprovalReviewView struct {
	ChallengeSHA256                string    `json:"challengeSha256"`
	ReviewRunID                    uint64    `json:"reviewRunId"`
	GitHubRunURL                   string    `json:"githubRunUrl"`
	ObservedAt                     time.Time `json:"observedAt"`
	RecordedAt                     time.Time `json:"recordedAt"`
	RequiresFreshStateVerification bool      `json:"requiresFreshStateVerification"`
	AuthorizesApply                bool      `json:"authorizesApply"`
}

// Keep existing v1 clients able to read the operation while newer clients can
// distinguish the signed containment diagnostic. The retained proof itself
// remains unchanged and is verified before this presentation-only projection.
type fleetLifecycleExecutionPreflightView struct {
	etcdstore.LifecycleExecutionPreflightObservation
	Detail string `json:"detail,omitempty"`
}

func projectLifecycleExecutionPreflight(observation etcdstore.LifecycleExecutionPreflightObservation) fleetLifecycleExecutionPreflightView {
	view := fleetLifecycleExecutionPreflightView{LifecycleExecutionPreflightObservation: observation}
	if observation.Code == "containment_unavailable" || observation.Code == "containment_unconfirmed" {
		view.Detail = observation.Code
		view.Code = "isolation_unconfirmed"
	}
	return view
}

type fleetLifecycleView struct {
	WorkloadObservation *etcdstore.LifecycleWorkloadObservation `json:"workloadObservation,omitempty"`
	operator.Operation
	RequestActorSHA256                 string                                                 `json:"requestActorSha256,omitempty"`
	Progress                           *fleetLifecycleProgressView                            `json:"progress,omitempty"`
	ApprovalDenial                     *etcdstore.LifecycleApprovalDenialObservation          `json:"approvalDenial,omitempty"`
	ApprovalReviewSelection            *etcdstore.LifecycleApprovalReviewSelection            `json:"approvalReviewSelection,omitempty"`
	ApprovalReview                     *fleetLifecycleApprovalReviewView                      `json:"approvalReview,omitempty"`
	ApprovalChallenge                  *etcdstore.LifecycleApprovalChallenge                  `json:"approvalChallenge,omitempty"`
	Inspection                         *etcdstore.ExternalRemovalInspectionView               `json:"inspection,omitempty"`
	InterruptionInspection             *etcdstore.ExternalRemovalInterruptionInspectionView   `json:"interruptionInspection,omitempty"`
	InterruptionObservation            *etcdstore.ExternalRemovalInterruptionObservation      `json:"interruptionObservation,omitempty"`
	LifecycleInterruptionInspection    *etcdstore.ReviewedLifecycleInterruptionInspectionView `json:"lifecycleInterruptionInspection,omitempty"`
	LifecycleInterruptionObservation   *etcdstore.ReviewedLifecycleInterruptionObservation    `json:"lifecycleInterruptionObservation,omitempty"`
	ReleasePreflightObservation        *fleetLifecycleReleasePreflightView                    `json:"releasePreflightObservation,omitempty"`
	HandoffObservation                 *fleetLifecycleHandoffObservationView                  `json:"handoffObservation,omitempty"`
	EffectStart                        *fleetLifecycleEffectStartView                         `json:"effectStart,omitempty"`
	TerminalObservation                *fleetLifecycleTerminalView                            `json:"terminalObservation,omitempty"`
	ScopedTerminalObservation          *fleetLifecycleScopedTerminalView                      `json:"scopedTerminalObservation,omitempty"`
	BackendObservation                 *fleetLifecycleBackendView                             `json:"backendObservation,omitempty"`
	PlanReview                         *operator.PlanReview                                   `json:"planReview,omitempty"`
	LifecyclePlanReview                *operator.LifecyclePlanReview                          `json:"lifecyclePlanReview,omitempty"`
	PlanSelection                      *etcdstore.LifecyclePlanSelection                      `json:"planSelection,omitempty"`
	PlanLaunch                         *etcdstore.LifecyclePlanLaunchView                     `json:"planLaunch,omitempty"`
	PlanVerification                   *etcdstore.LifecyclePlanVerificationView               `json:"planVerification,omitempty"`
	ExecutionRequest                   *etcdstore.LifecycleExecutionRequestView               `json:"executionRequest,omitempty"`
	ExternalRemovalExecutionRequest    *etcdstore.ExternalRemovalExecutionRequest             `json:"externalRemovalExecutionRequest,omitempty"`
	ExternalRemovalExecutionDispatch   *etcdstore.ExternalRemovalExecutionDispatch            `json:"externalRemovalExecutionDispatch,omitempty"`
	ExternalRemovalExecutionWithdrawal *etcdstore.ExternalRemovalExecutionWithdrawal          `json:"externalRemovalExecutionWithdrawal,omitempty"`
	ExternalRemovalExecutionPreflight  *etcdstore.ExternalRemovalExecutionPreflight           `json:"externalRemovalExecutionPreflight,omitempty"`
	ExecutionPreflight                 *fleetLifecycleExecutionPreflightView                  `json:"executionPreflight,omitempty"`
	ExecutionDispatch                  *etcdstore.LifecycleExecutionDispatch                  `json:"executionDispatch,omitempty"`
	ExecutionReturned                  *etcdstore.LifecycleExecutionReturned                  `json:"executionReturned,omitempty"`
	TerminalDiagnostic                 *etcdstore.LifecycleTerminalDiagnostic                 `json:"terminalDiagnostic,omitempty"`
	ApprovalObservation                *fleetLifecycleApprovalView                            `json:"approvalObservation,omitempty"`
	ReservationObservation             *fleetLifecycleReservationView                         `json:"reservationObservation,omitempty"`
	ApprovalRequest                    *etcdstore.ExternalRemovalApprovalRequest              `json:"approvalRequest,omitempty"`
	AdmissionObservation               *fleetLifecycleAdmissionView                           `json:"admissionObservation,omitempty"`
	StageRequests                      []etcdstore.ExternalRemovalStageView                   `json:"stageRequests,omitempty"`
}

type lifecycleWorkloadReader interface {
	ReadLifecycleWorkloadObservation(context.Context, string) (etcdstore.LifecycleWorkloadObservation, error)
}

func projectWorkloadObservation(ctx context.Context, reader lifecycleWorkloadReader, action operator.Action, terminal etcdstore.ReviewedLifecycleTerminalReceipt) (*etcdstore.LifecycleWorkloadObservation, error) {
	observation, err := reader.ReadLifecycleWorkloadObservation(ctx, terminal.OperationID)
	if errors.Is(err, etcdstore.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if (action != operator.Install && action != operator.Change) || !observation.MatchesTerminal(terminal) {
		return nil, etcdstore.ErrLifecycleIntentConflict
	}
	return &observation, nil
}

func lifecycleView(ctx context.Context, reader lifecycleMarkerReader, operation operator.Operation) (fleetLifecycleView, error) {
	view := fleetLifecycleView{Operation: operation}
	if executionReader, ok := reader.(interface {
		ReadLifecycleExecutionRequest(context.Context, string) (etcdstore.LifecycleExecutionRequestView, error)
	}); ok && operation.Action != operator.ReconcileExternal {
		request, err := executionReader.ReadLifecycleExecutionRequest(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if operation.Plan == nil || request.Request.OperationID != operation.ID || request.Request.TargetID != operation.TargetID || request.Request.Action != operation.Action || request.Request.PlanDigest != operation.Plan.Digest || request.Request.AuthorizesApply || request.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.ExecutionRequest = &request
		}
	}
	if preflightReader, ok := reader.(interface {
		ReadLifecycleExecutionPreflight(context.Context, string) (etcdstore.LifecycleExecutionPreflightObservation, error)
	}); ok && view.ExecutionRequest != nil {
		observation, err := preflightReader.ReadLifecycleExecutionPreflight(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			request := view.ExecutionRequest.Request
			if observation.OperationID != operation.ID || observation.TargetID != operation.TargetID || observation.ChallengeSHA256 != request.ChallengeSHA256 || observation.ReviewRunID != request.ReviewRunID || observation.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			projected := projectLifecycleExecutionPreflight(observation)
			if detailReader, ok := reader.(interface {
				ReadLifecycleExecutionPreflightDetail(context.Context, string, etcdstore.LifecycleExecutionPreflightObservation) (etcdstore.LifecycleExecutionPreflightDetail, error)
			}); ok && (observation.Code == "isolation_unconfirmed" || observation.Code == "protected_scope_unconfirmed") {
				detail, detailErr := detailReader.ReadLifecycleExecutionPreflightDetail(ctx, operation.ID, observation)
				if detailErr != nil && !errors.Is(detailErr, etcdstore.ErrNotFound) {
					return fleetLifecycleView{}, detailErr
				}
				if detailErr == nil {
					projected.Detail = detail.Code
				}
			}
			view.ExecutionPreflight = &projected
		}
	}
	if dispatchReader, ok := reader.(interface {
		ReadLifecycleExecutionDispatch(context.Context, string) (etcdstore.LifecycleExecutionDispatch, error)
	}); ok && view.ExecutionRequest != nil {
		dispatch, err := dispatchReader.ReadLifecycleExecutionDispatch(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			claim := view.ExecutionRequest.Claim
			if claim == nil || dispatch.AttemptID != claim.AttemptID || dispatch.RecordedBy != claim.ClaimedBy || dispatch.OperationID != operation.ID || dispatch.TargetID != operation.TargetID || dispatch.PlanDigest != view.ExecutionRequest.Request.PlanDigest || dispatch.DeliveryConfirmed || dispatch.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.ExecutionDispatch = &dispatch
		}
	}
	if returnedReader, ok := reader.(interface {
		ReadLifecycleExecutionReturned(context.Context, string) (etcdstore.LifecycleExecutionReturned, error)
	}); ok && view.ExecutionRequest != nil {
		returned, err := returnedReader.ReadLifecycleExecutionReturned(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			d := view.ExecutionDispatch
			if d == nil || returned.OperationID != operation.ID || returned.TargetID != operation.TargetID || returned.AttemptID != d.AttemptID || returned.PlanDigest != d.PlanDigest || returned.BindingSHA256 != d.BindingSHA256 || returned.WriterGeneration != d.WriterGeneration || returned.ReportedBy != d.RecordedBy || returned.ScopeVerified || returned.WorkloadReadiness != "not_checked" || returned.ReleasesFence || returned.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.ExecutionReturned = &returned
		}
	}
	if diagnosticReader, ok := reader.(interface {
		ReadLifecycleTerminalDiagnostic(context.Context, string) (etcdstore.LifecycleTerminalDiagnostic, error)
	}); ok && view.ExecutionRequest != nil {
		diagnostic, err := diagnosticReader.ReadLifecycleTerminalDiagnostic(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			returned := view.ExecutionReturned
			if returned == nil || diagnostic.OperationID != operation.ID || diagnostic.TargetID != operation.TargetID || diagnostic.AttemptID != returned.AttemptID || diagnostic.BindingSHA256 != returned.BindingSHA256 || diagnostic.WriterGeneration != returned.WriterGeneration || diagnostic.Code != "verification_unconfirmed" || diagnostic.ReleasesFence || diagnostic.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.TerminalDiagnostic = &diagnostic
		}
	}
	if launchReader, ok := reader.(interface {
		ReadLifecyclePlanLaunch(context.Context, string) (etcdstore.LifecyclePlanLaunchView, error)
	}); ok && operation.Action != operator.ReconcileExternal {
		launch, err := launchReader.ReadLifecyclePlanLaunch(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if launch.Request.OperationID != operation.ID || launch.Request.TargetID != operation.TargetID || launch.Request.Action != operation.Action || launch.Request.SourceCommit != operation.SourceCommit || launch.Request.AuthorizesApply || launch.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.PlanLaunch = &launch
		}
	}
	if dispatchReader, ok := reader.(interface {
		ReadLifecyclePlanVerification(context.Context, string) (etcdstore.LifecyclePlanVerificationView, error)
	}); ok && operation.Action != operator.ReconcileExternal {
		verification, err := dispatchReader.ReadLifecyclePlanVerification(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if verification.Request.OperationID != operation.ID || verification.Request.TargetID != operation.TargetID || verification.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.PlanVerification = &verification
		}
	}
	if selectionReader, ok := reader.(interface {
		ReadLifecyclePlanSelection(context.Context, string) (etcdstore.LifecyclePlanSelection, error)
	}); ok && operation.Action != operator.ReconcileExternal {
		selection, err := selectionReader.ReadLifecyclePlanSelection(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if selection.OperationID != operation.ID || selection.TargetID != operation.TargetID || selection.Action != operation.Action || selection.SourceCommit != operation.SourceCommit || selection.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.PlanSelection = &selection
		}
	}
	if challengeReader, ok := reader.(interface {
		ReadLifecycleApprovalChallenge(context.Context, string) (etcdstore.LifecycleApprovalChallenge, error)
	}); ok && operation.Action != operator.ReconcileExternal {
		challenge, err := challengeReader.ReadLifecycleApprovalChallenge(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if operation.Plan == nil || challenge.Binding.OperationID != operation.ID || challenge.Binding.TargetID != operation.TargetID || challenge.Binding.Action != operation.Action || challenge.Binding.SourceCommit != operation.SourceCommit || challenge.Binding.Plan != *operation.Plan || challenge.Approved || challenge.AuthorizesApply || !challenge.RequiresFreshStateVerification {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.ApprovalChallenge = &challenge
		}
	}
	if reviewReader, ok := reader.(interface {
		ReadLifecycleApprovalReviewSelection(context.Context, string) (etcdstore.LifecycleApprovalReviewSelection, error)
		ReadLifecycleApprovalReview(context.Context, string) (etcdstore.LifecycleApprovalReviewObservation, error)
	}); ok && operation.Action != operator.ReconcileExternal {
		selected, err := reviewReader.ReadLifecycleApprovalReviewSelection(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if view.ApprovalChallenge == nil || selected.OperationID != operation.ID || selected.TargetID != operation.TargetID || selected.ChallengeSHA256 != view.ApprovalChallenge.BindingSHA256 || selected.ReviewRunID < 1 || selected.ReviewRunID > 9007199254740991 || selected.RequestedAt.IsZero() || selected.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.ApprovalReviewSelection = &selected
			observed, readErr := reviewReader.ReadLifecycleApprovalReview(ctx, operation.ID)
			if readErr != nil && !errors.Is(readErr, etcdstore.ErrNotFound) {
				return fleetLifecycleView{}, readErr
			}
			if readErr == nil {
				if observed.OperationID != operation.ID || observed.TargetID != operation.TargetID || observed.Evidence.ChallengeSHA256 != selected.ChallengeSHA256 || observed.Evidence.ReviewRunID != selected.ReviewRunID || observed.Evidence.SourceCommit != operation.SourceCommit || observed.Evidence.ObservedAt.IsZero() || observed.RecordedAt.IsZero() || !observed.RequiresFreshStateVerification || observed.AuthorizesApply {
					return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
				}
				view.ApprovalReview = &fleetLifecycleApprovalReviewView{ChallengeSHA256: selected.ChallengeSHA256, ReviewRunID: selected.ReviewRunID, GitHubRunURL: fmt.Sprintf("https://github.com/antiartificial/norn-fleet/actions/runs/%d", selected.ReviewRunID), ObservedAt: observed.Evidence.ObservedAt, RecordedAt: observed.RecordedAt, RequiresFreshStateVerification: true}
			}
		}
	}
	if denied, ok := reader.(lifecycleDenialReader); ok && operation.Action != operator.ReconcileExternal && view.ApprovalReviewSelection != nil {
		receipt, err := denied.ReadLifecycleApprovalDenial(ctx, operation.ID)
		if err == nil {
			selected := view.ApprovalReviewSelection
			if view.ApprovalReview != nil || view.ExecutionRequest != nil || operation.Phase != operator.Planned ||
				receipt.OperationID != operation.ID || receipt.TargetID != operation.TargetID || receipt.Evidence.SourceCommit != operation.SourceCommit ||
				receipt.Evidence.ChallengeSHA256 != selected.ChallengeSHA256 || receipt.Evidence.ReviewRunID != selected.ReviewRunID ||
				receipt.Evidence.Decision != "deny" || receipt.AuthorizesApply || receipt.ReleasesFence || receipt.RecordedAt.IsZero() {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.ApprovalDenial = &receipt
		} else if !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
	}
	if stageReader, ok := reader.(interface {
		ReadExternalRemovalStage(context.Context, string, string) (etcdstore.ExternalRemovalStageView, error)
	}); ok && operation.Action == operator.ReconcileExternal {
		for _, stage := range []string{"refresh-inputs", "plan", "reserve", "approval-request", "admit"} {
			result, err := stageReader.ReadExternalRemovalStage(ctx, operation.ID, stage)
			if errors.Is(err, etcdstore.ErrNotFound) {
				continue
			}
			if err != nil || result.Request.OperationID != operation.ID || result.Request.TargetID != operation.TargetID || result.Request.Stage != stage || result.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.StageRequests = append(view.StageRequests, result)
		}
	}
	if operation.Plan != nil {
		review, err := reader.ReadFleetLifecyclePlanReview(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if operation.Action != operator.ReconcileExternal || review.ValidateExternalRemovalReview(*operation.Plan) != nil {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.PlanReview = &review
		}
	}
	if reviewReader, ok := reader.(interface {
		ReadLifecyclePlanReview(context.Context, string) (operator.LifecyclePlanReview, error)
	}); ok && operation.Action != operator.ReconcileExternal && operation.Plan != nil {
		review, err := reviewReader.ReadLifecyclePlanReview(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if review.Validate(*operation.Plan, operation.Action) != nil {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
			}
			view.LifecyclePlanReview = &review
		}
	}
	if operation.Action != operator.ReconcileExternal {
		var reviewedAdmission *etcdstore.ReviewedLifecycleAdmissionObservation
		var reviewedStart *etcdstore.ReviewedLifecycleEffectStart
		if reservationReader, ok := reader.(interface {
			ReadReviewedLifecycleReservation(context.Context, string) (etcdstore.ReviewedLifecycleReservation, error)
		}); ok {
			reservation, err := reservationReader.ReadReviewedLifecycleReservation(ctx, operation.ID)
			switch {
			case err == nil:
				if operation.Plan == nil || view.ApprovalReview == nil || reservation.OperationID != operation.ID || reservation.TargetID != operation.TargetID || reservation.PlanDigest != operation.Plan.Digest || reservation.FenceGeneration < 1 || reservation.AuthorityEpoch < 1 || reservation.AuthorizesApply {
					return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
				}
				now := time.Now().UTC()
				view.ReservationObservation = &fleetLifecycleReservationView{Status: "held", ObservedAt: &now, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch}
			case errors.Is(err, etcdstore.ErrNotFound):
			default:
				view.ReservationObservation = &fleetLifecycleReservationView{Status: "unconfirmed"}
			}
		}
		if admissionReader, ok := reader.(interface {
			ReadReviewedLifecycleAdmission(context.Context, string) (etcdstore.ReviewedLifecycleAdmissionObservation, error)
		}); ok {
			admission, err := admissionReader.ReadReviewedLifecycleAdmission(ctx, operation.ID)
			if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
				return fleetLifecycleView{}, err
			}
			if err == nil {
				if operation.Plan == nil || view.ApprovalReview == nil || admission.OperationID != operation.ID || admission.TargetID != operation.TargetID || admission.PlanDigest != operation.Plan.Digest || admission.FenceGeneration < 1 || admission.AuthorityEpoch < 1 || admission.WriterGeneration < 1 || admission.RecordedAt.IsZero() || admission.ObservedAt.IsZero() || !admission.BackendFenceHeld || admission.AuthorizesApply {
					return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
				}
				view.AdmissionObservation = &fleetLifecycleAdmissionView{RecordedAt: admission.RecordedAt, JournalAdmittedAt: admission.JournalAdmittedAt, JournalExpiresAt: admission.JournalExpiresAt, ObservedAt: admission.ObservedAt, WriterGeneration: admission.WriterGeneration, BackendFenceHeldAtObservation: true, Expired: !time.Now().Before(admission.JournalExpiresAt)}
				reviewedAdmission = &admission
			}
		}
		if startReader, ok := reader.(interface {
			ReadReviewedLifecycleEffectStart(context.Context, string) (etcdstore.ReviewedLifecycleEffectStart, error)
		}); ok {
			marker, err := startReader.ReadReviewedLifecycleEffectStart(ctx, operation.ID)
			if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
				return fleetLifecycleView{}, err
			}
			if err == nil {
				if operation.Phase != operator.Planned || operation.Plan == nil || view.ApprovalReview == nil || reviewedAdmission == nil || marker.BindingSHA256 != reviewedAdmission.BindingSHA256 || marker.FenceGeneration != reviewedAdmission.FenceGeneration || marker.AuthorityEpoch != reviewedAdmission.AuthorityEpoch || marker.OperationID != operation.ID || marker.TargetID != operation.TargetID || marker.PlanDigest != operation.Plan.Digest || marker.FenceGeneration < 1 || marker.AuthorityEpoch < 1 || marker.RecordedAt.IsZero() {
					return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
				}
				view.EffectStart = &fleetLifecycleEffectStartView{Status: "outcome_unknown", RecordedAt: marker.RecordedAt, FenceGeneration: marker.FenceGeneration, AuthorityEpoch: marker.AuthorityEpoch, PreflightSHA256: marker.PreflightSHA256}
				reviewedStart = &marker
			}
		}
		if terminalReader, ok := reader.(interface {
			ReadReviewedLifecycleTerminal(context.Context, string) (etcdstore.ReviewedLifecycleTerminalReceipt, error)
		}); ok {
			terminal, err := terminalReader.ReadReviewedLifecycleTerminal(ctx, operation.ID)
			if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
				return fleetLifecycleView{}, err
			}
			if err == nil {
				if reviewedStart == nil || reviewedAdmission == nil || operation.Plan == nil || terminal.OperationID != operation.ID || terminal.TargetID != operation.TargetID || terminal.PlanDigest != operation.Plan.Digest || terminal.FenceGeneration != reviewedStart.FenceGeneration || terminal.AuthorityEpoch != reviewedStart.AuthorityEpoch || terminal.Evidence.BindingSHA256 != reviewedStart.BindingSHA256 || terminal.Evidence.WriterGeneration != reviewedAdmission.WriterGeneration || terminal.Evidence.WriterHolder != reviewedAdmission.WriterHolder || terminal.Evidence.JournalCompletedAt.Before(reviewedStart.RecordedAt.Add(-5*time.Second)) || terminal.RecordedAt.IsZero() || terminal.WorkloadReadiness != "not_checked" || terminal.AuthorizesApply || terminal.ReleasesFence {
					return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
				}
				view.EffectStart.Status = "scope_verified"
				view.ScopedTerminalObservation = &fleetLifecycleScopedTerminalView{RecordedAt: terminal.RecordedAt, PostLineage: terminal.Evidence.PostLineage, PostSerial: terminal.Evidence.PostSerial, PostBackendVersionID: terminal.Evidence.PostBackendVersionID, PostStateSHA256: terminal.Evidence.PostStateSHA256, TerminalEvidenceSHA256: terminal.Evidence.TerminalEvidenceSHA256, WorkloadReadiness: "not_checked"}
				if observations, ok := reader.(lifecycleWorkloadReader); ok {
					view.WorkloadObservation, err = projectWorkloadObservation(ctx, observations, operation.Action, terminal)
					if err != nil {
						return fleetLifecycleView{}, err
					}
				}
			}
		}
		if interruptionReader, ok := reader.(interface {
			ReadReviewedLifecycleInterruptionInspection(context.Context, string) (etcdstore.ReviewedLifecycleInterruptionInspectionView, error)
			ReadReviewedLifecycleInterruptionObservationAttempt(context.Context, string, string) (etcdstore.ReviewedLifecycleInterruptionObservation, error)
		}); ok {
			inspection, readErr := interruptionReader.ReadReviewedLifecycleInterruptionInspection(ctx, operation.ID)
			if readErr != nil && !errors.Is(readErr, etcdstore.ErrNotFound) {
				return fleetLifecycleView{}, readErr
			}
			if readErr == nil {
				if reviewedAdmission == nil || operation.Plan == nil || inspection.Request.OperationID != operation.ID || inspection.Request.TargetID != operation.TargetID || inspection.Request.WriterGeneration != reviewedAdmission.WriterGeneration || inspection.Request.AuthorizesRelease || inspection.AuthorizesRelease {
					return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
				}
				view.LifecycleInterruptionInspection = &inspection
				if inspection.Status == "observed" {
					observation, err := interruptionReader.ReadReviewedLifecycleInterruptionObservationAttempt(ctx, operation.ID, inspection.Request.AttemptID)
					if err != nil || observation.Evidence.BindingSHA256 != reviewedAdmission.BindingSHA256 || observation.Evidence.WriterHolder != reviewedAdmission.WriterHolder || observation.TargetID != operation.TargetID || observation.PlanDigest != operation.Plan.Digest || observation.AuthorizesApply || observation.AuthorizesRetry || observation.ReleasesFence || observation.WorkloadReadiness != "not_checked" {
						return fleetLifecycleView{}, etcdstore.ErrLifecycleIntentConflict
					}
					view.LifecycleInterruptionObservation = &observation
				}
			}
		}
		return view, nil
	}
	if operation.Action == operator.ReconcileExternal && operation.Plan != nil {
		reservation, err := reader.ReadLifecycleReservation(ctx, operation.ID)
		switch {
		case err == nil:
			if reservation.OperationID != operation.ID || reservation.TargetID != operation.TargetID || reservation.PlanDigest != operation.Plan.Digest || reservation.FenceGeneration < 1 || reservation.AuthorityEpoch < 1 {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			now := time.Now().UTC()
			view.ReservationObservation = &fleetLifecycleReservationView{Status: "held", ObservedAt: &now, FenceGeneration: reservation.FenceGeneration, AuthorityEpoch: reservation.AuthorityEpoch, AuthorizesApply: false}
		case errors.Is(err, etcdstore.ErrNotFound):
			// No reservation record was returned; do not infer backend state.
		default:
			// A stale epoch, changed fence, signature failure, or unavailable
			// read must never be projected as free.
			view.ReservationObservation = &fleetLifecycleReservationView{Status: "unconfirmed", AuthorizesApply: false}
		}
	}
	if requestReader, ok := reader.(interface {
		ReadExternalRemovalApprovalRequest(context.Context, string) (etcdstore.ExternalRemovalApprovalRequest, error)
	}); ok && operation.Action == operator.ReconcileExternal && operation.Plan != nil {
		request, err := requestReader.ReadExternalRemovalApprovalRequest(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if request.OperationID != operation.ID || request.Binding.TargetID != operation.TargetID || request.Binding.PlanBinarySHA256 != operation.Plan.Digest || request.AuthorizesApply || !request.RequiresFreshVerification {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.ApprovalRequest = &request
		}
	}
	var signedAdmission *etcdstore.ExternalRemovalAdmissionObservation
	if admissionReader, ok := reader.(interface {
		ReadExternalRemovalAdmission(context.Context, string) (etcdstore.ExternalRemovalAdmissionObservation, error)
	}); ok && operation.Action == operator.ReconcileExternal && operation.Plan != nil {
		admission, err := admissionReader.ReadExternalRemovalAdmission(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if view.ApprovalRequest == nil || admission.OperationID != operation.ID || admission.TargetID != operation.TargetID || admission.PlanDigest != operation.Plan.Digest ||
				admission.FenceGeneration != view.ApprovalRequest.Binding.TargetFenceGeneration || admission.AuthorityEpoch != view.ApprovalRequest.Binding.AuthorityEpoch ||
				admission.Evidence.WriterGeneration < 1 || admission.Evidence.JournalAdmittedAt.IsZero() || admission.Evidence.ObservedAt.IsZero() ||
				!admission.Evidence.JournalExpiresAt.After(admission.Evidence.JournalAdmittedAt) || admission.RecordedAt.IsZero() || admission.AuthorizesApply || admission.ReleasesFence {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.AdmissionObservation = &fleetLifecycleAdmissionView{RecordedAt: admission.RecordedAt, JournalAdmittedAt: admission.Evidence.JournalAdmittedAt,
				JournalExpiresAt: admission.Evidence.JournalExpiresAt, ObservedAt: admission.Evidence.ObservedAt, WriterGeneration: admission.Evidence.WriterGeneration,
				BackendFenceHeldAtObservation: admission.Evidence.BackendFenceHeld, Expired: !time.Now().Before(admission.Evidence.JournalExpiresAt), AuthorizesApply: false}
			signedAdmission = &admission
		}
	}
	if executionReader, ok := reader.(interface {
		ReadExternalRemovalExecutionRequest(context.Context, string) (etcdstore.ExternalRemovalExecutionRequest, error)
		ReadExternalRemovalExecutionDispatch(context.Context, string) (etcdstore.ExternalRemovalExecutionDispatch, error)
	}); ok && operation.Action == operator.ReconcileExternal {
		request, err := executionReader.ReadExternalRemovalExecutionRequest(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if signedAdmission == nil || operation.Plan == nil || request.TargetID != operation.TargetID || request.PlanDigest != operation.Plan.Digest || !externalRemovalRequestMatchesAdmission(request, *signedAdmission) {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.ExternalRemovalExecutionRequest = &request
		}
		dispatch, err := executionReader.ReadExternalRemovalExecutionDispatch(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			if view.ExternalRemovalExecutionRequest == nil || dispatch.TargetID != operation.TargetID || !externalRemovalDispatchMatchesRequest(dispatch, *view.ExternalRemovalExecutionRequest) {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.ExternalRemovalExecutionDispatch = &dispatch
		}
	}
	if preflightReader, ok := reader.(interface {
		ReadExternalRemovalExecutionPreflight(context.Context, string) (etcdstore.ExternalRemovalExecutionPreflight, error)
	}); ok && view.ExternalRemovalExecutionRequest != nil {
		observation, err := preflightReader.ReadExternalRemovalExecutionPreflight(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			request := view.ExternalRemovalExecutionRequest
			if observation.OperationID != operation.ID || observation.TargetID != request.TargetID || observation.BindingSHA256 != request.BindingSHA256 || observation.WriterGeneration != request.WriterGeneration || observation.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.ExternalRemovalExecutionPreflight = &observation
		}
	}
	if withdrawalReader, ok := reader.(interface {
		ReadExternalRemovalExecutionWithdrawal(context.Context, string) (etcdstore.ExternalRemovalExecutionWithdrawal, error)
	}); ok && view.ExternalRemovalExecutionRequest != nil {
		withdrawal, err := withdrawalReader.ReadExternalRemovalExecutionWithdrawal(ctx, operation.ID)
		if err != nil && !errors.Is(err, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, err
		}
		if err == nil {
			request := view.ExternalRemovalExecutionRequest
			if view.ExternalRemovalExecutionDispatch != nil || withdrawal.OperationID != operation.ID || withdrawal.TargetID != request.TargetID || withdrawal.PlanDigest != request.PlanDigest || withdrawal.BindingSHA256 != request.BindingSHA256 || withdrawal.WriterGeneration != request.WriterGeneration || withdrawal.WriterHolder != request.WriterHolder || withdrawal.AuthorizesApply || withdrawal.ReleasesFence {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.ExternalRemovalExecutionWithdrawal = &withdrawal
		}
	}
	approval, approvalErr := reader.ReadExternalRemovalApproval(ctx, operation.ID)
	if approvalErr != nil && !errors.Is(approvalErr, etcdstore.ErrNotFound) {
		return fleetLifecycleView{}, approvalErr
	}
	if approvalErr == nil {
		if operation.Action != operator.ReconcileExternal || operation.Plan == nil || view.PlanReview == nil || approval.OperationID != operation.ID ||
			approval.TargetID != operation.TargetID || approval.Evidence.Plan != *operation.Plan || approval.FenceGeneration < 1 || approval.AuthorityEpoch < 1 ||
			approval.Evidence.GitHubRunID < 1 || approval.Evidence.GitHubRunID > 9007199254740991 || approval.RecordedAt.IsZero() ||
			approval.Evidence.ExpiresAt.IsZero() || approval.AuthorizesApply {
			return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
		}
		view.ApprovalObservation = &fleetLifecycleApprovalView{RecordedAt: approval.RecordedAt, ExpiresAt: approval.Evidence.ExpiresAt,
			GitHubRunURL:        fmt.Sprintf("https://github.com/antiartificial/norn-fleet/actions/runs/%d", approval.Evidence.GitHubRunID),
			OwnerApprovalSHA256: approval.Evidence.OwnerApprovalSHA256, GitHubReviewSHA256: approval.Evidence.GitHubReviewSHA256,
			Expired: !time.Now().Before(approval.Evidence.ExpiresAt), AuthorizesApply: false}
	}
	if interruptionReader, ok := reader.(interface {
		ReadExternalRemovalInterruptionInspection(context.Context, string) (etcdstore.ExternalRemovalInterruptionInspectionView, error)
		ReadExternalRemovalInterruptionObservationAttempt(context.Context, string, string) (etcdstore.ExternalRemovalInterruptionObservation, error)
	}); ok && operation.Action == operator.ReconcileExternal {
		inspection, readErr := interruptionReader.ReadExternalRemovalInterruptionInspection(ctx, operation.ID)
		if readErr != nil && !errors.Is(readErr, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, readErr
		}
		if readErr == nil {
			if signedAdmission == nil || inspection.Request.OperationID != operation.ID || inspection.Request.TargetID != operation.TargetID || inspection.Request.WriterGeneration != signedAdmission.Evidence.WriterGeneration || inspection.Request.AuthorizesRelease || inspection.AuthorizesRelease {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.InterruptionInspection = &inspection
			if inspection.Status == "observed" {
				observation, err := interruptionReader.ReadExternalRemovalInterruptionObservationAttempt(ctx, operation.ID, inspection.Request.AttemptID)
				if err != nil || observation.Evidence.BindingSHA256 != signedAdmission.Evidence.BindingSHA256 || observation.Evidence.WriterHolder != signedAdmission.Evidence.WriterHolder || observation.TargetID != operation.TargetID || observation.PlanDigest != operation.Plan.Digest || observation.AuthorizesApply || observation.AuthorizesRetry || observation.ReleasesFence || observation.ProviderAbsenceEstablished || observation.ProtectedDestroyPerformed {
					return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
				}
				view.InterruptionObservation = &observation
			}
		}
	}
	marker, err := reader.ReadExternalRemovalEffectStart(ctx, operation.ID)
	missingStart := errors.Is(err, etcdstore.ErrNotFound)
	if err != nil && !missingStart {
		return fleetLifecycleView{}, err
	}
	terminal, terminalErr := reader.ReadExternalRemovalTerminal(ctx, operation.ID)
	if terminalErr != nil && !errors.Is(terminalErr, etcdstore.ErrNotFound) {
		return fleetLifecycleView{}, terminalErr
	}
	backend, backendErr := reader.ReadExternalRemovalBackend(ctx, operation.ID)
	if backendErr != nil && !errors.Is(backendErr, etcdstore.ErrNotFound) {
		return fleetLifecycleView{}, backendErr
	}
	if backendErr == nil && (missingStart || terminalErr != nil) {
		return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
	}
	if !missingStart && (view.ExternalRemovalExecutionWithdrawal != nil || approvalErr != nil || marker.BindingSHA256 != approval.Evidence.BindingSHA256 ||
		marker.PreflightSHA256 != approval.Evidence.PreflightSHA256 || marker.FenceGeneration != approval.FenceGeneration ||
		marker.AuthorityEpoch != approval.AuthorityEpoch || marker.RecordedAt.Before(approval.RecordedAt) || marker.ExpiresAt.After(approval.Evidence.ExpiresAt)) {
		return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
	}
	if missingStart {
		if terminalErr == nil {
			return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
		}
		return view, nil
	}
	// A start marker is evidence of admission, never evidence of a completed effect.
	if operation.Action != operator.ReconcileExternal || operation.Phase != operator.Planned || operation.Plan == nil ||
		marker.OperationID != operation.ID || marker.TargetID != operation.TargetID || marker.PlanDigest != operation.Plan.Digest ||
		marker.FenceGeneration < 1 || marker.AuthorityEpoch < 1 || marker.RecordedAt.IsZero() {
		return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
	}
	view.EffectStart = &fleetLifecycleEffectStartView{Status: "outcome_unknown", RecordedAt: marker.RecordedAt,
		FenceGeneration: marker.FenceGeneration, AuthorityEpoch: marker.AuthorityEpoch, PreflightSHA256: marker.PreflightSHA256}
	if terminalErr == nil {
		if terminal.OperationID != operation.ID || terminal.TargetID != operation.TargetID || terminal.PlanDigest != operation.Plan.Digest ||
			terminal.FenceGeneration != marker.FenceGeneration || terminal.AuthorityEpoch != marker.AuthorityEpoch ||
			terminal.StartPreflightSHA256 != marker.PreflightSHA256 || terminal.Evidence.BindingSHA256 != marker.BindingSHA256 ||
			terminal.Evidence.PostLineage != operation.Plan.State.Lineage || operation.Plan.State.Serial == math.MaxUint64 ||
			terminal.Evidence.PostSerial != operation.Plan.State.Serial+1 || terminal.Evidence.PostVersion < 1 || terminal.Evidence.PostBackendVersionID == "" ||
			terminal.Evidence.PostBackendVersionID == operation.Plan.State.BackendVersion || terminal.Evidence.PostStateSHA256 == "" ||
			terminal.Evidence.PostStateSHA256 == operation.Plan.State.SnapshotSHA256 || terminal.Evidence.TerminalEvidenceSHA256 == "" ||
			terminal.Evidence.FirstProviderZeroSHA256 == "" || terminal.Evidence.SecondProviderZeroSHA256 == "" ||
			terminal.Evidence.FirstProviderZeroSHA256 == terminal.Evidence.SecondProviderZeroSHA256 ||
			terminal.RecordedAt.Before(marker.RecordedAt) || terminal.ProtectedDestroyPerformed {
			return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
		}
		view.EffectStart.Status = "poststate_verified"
		view.TerminalObservation = &fleetLifecycleTerminalView{RecordedAt: terminal.RecordedAt,
			PostLineage: terminal.Evidence.PostLineage, PostSerial: terminal.Evidence.PostSerial, PostVersion: terminal.Evidence.PostVersion,
			PostBackendVersionID: terminal.Evidence.PostBackendVersionID, PostStateSHA256: terminal.Evidence.PostStateSHA256,
			FirstProviderZeroSHA256: terminal.Evidence.FirstProviderZeroSHA256, SecondProviderZeroSHA256: terminal.Evidence.SecondProviderZeroSHA256,
			TerminalEvidenceSHA256: terminal.Evidence.TerminalEvidenceSHA256, ReceiptReleasesFence: false,
			ProtectedDestroyPerformed: false}
		if terminal.Evidence.ContractDisclosure != nil {
			if view.ApprovalRequest == nil {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			report, err := terminal.Evidence.ContractReport(view.ApprovalRequest.Binding.PlanJSONSHA256)
			if err != nil || report == nil {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.TerminalObservation.ContractReport = report
		}
	}
	if backendErr == nil {
		if signedAdmission == nil || backend.SchemaVersion != "norn.external-removal-backend-observation/v1" || backend.OperationID != operation.ID ||
			backend.TargetID != operation.TargetID || backend.PlanDigest != operation.Plan.Digest ||
			backend.FenceGeneration != marker.FenceGeneration || backend.AuthorityEpoch != marker.AuthorityEpoch ||
			backend.Evidence.BindingSHA256 != terminal.Evidence.BindingSHA256 ||
			backend.Evidence.TerminalEvidenceSHA256 != terminal.Evidence.TerminalEvidenceSHA256 ||
			backend.Evidence.WriterGeneration < 1 || uuid.Validate(backend.Evidence.WriterHolder) != nil ||
			backend.Evidence.WriterGeneration != signedAdmission.Evidence.WriterGeneration || backend.Evidence.WriterHolder != signedAdmission.Evidence.WriterHolder ||
			backend.Evidence.BindingSHA256 != signedAdmission.Evidence.BindingSHA256 || backend.Evidence.JournalCompletedAt.Before(signedAdmission.Evidence.JournalAdmittedAt) ||
			backend.Evidence.JournalCompletedAt.IsZero() || !backend.Evidence.BackendFenceHeld ||
			backend.RecordedAt.IsZero() || backend.RecordedAt.Before(terminal.RecordedAt) ||
			backend.ReleasesFence || backend.AuthorizesApply {
			return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
		}
		view.BackendObservation = &fleetLifecycleBackendView{RecordedAt: backend.RecordedAt,
			JournalCompletedAt: backend.Evidence.JournalCompletedAt, WriterGeneration: backend.Evidence.WriterGeneration,
			BackendFenceHeldAtObservation: true, ReceiptReleasesFence: false}
	}
	if inspectionReader, ok := reader.(interface {
		ReadExternalRemovalInspection(context.Context, string) (etcdstore.ExternalRemovalInspectionView, error)
	}); ok && operation.Action == operator.ReconcileExternal {
		inspection, readErr := inspectionReader.ReadExternalRemovalInspection(ctx, operation.ID)
		if readErr != nil && !errors.Is(readErr, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, readErr
		}
		if readErr == nil {
			if backendErr != nil || inspection.Request.SchemaVersion != "norn.external-removal-inspection-request/v1" || inspection.Request.OperationID != operation.ID || inspection.Request.TargetID != operation.TargetID || inspection.Request.WriterGeneration != backend.Evidence.WriterGeneration || uuid.Validate(inspection.Request.AttemptID) != nil || inspection.Request.RequestedAt.IsZero() || inspection.Request.RequestedBy == "" || inspection.Request.AuthorizesRelease || inspection.AuthorizesRelease {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			if inspection.Status != "queued" && inspection.Status != "inspection_unconfirmed" && inspection.Status != "observed" && inspection.Status != "inspection_failed" && inspection.Status != "publication_unconfirmed" {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			if (inspection.Status == "queued" && inspection.Claim != nil) || (inspection.Status != "queued" && (inspection.Claim == nil || inspection.Claim.OperationID != operation.ID || inspection.Claim.AttemptID != inspection.Request.AttemptID || inspection.Claim.ClaimedAt.IsZero() || inspection.Claim.AuthorizesRelease)) {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			failed := inspection.Status == "inspection_failed" || inspection.Status == "publication_unconfirmed"
			if failed != (inspection.Failure != nil) || (failed && (inspection.Failure.OperationID != operation.ID || inspection.Failure.AttemptID != inspection.Request.AttemptID || inspection.Failure.Code != inspection.Status || inspection.Failure.AuthorizesRelease || inspection.Failure.RecordedAt.IsZero())) {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.Inspection = &inspection
		}
	}
	if preflightReader, ok := reader.(interface {
		ReadExternalRemovalReleasePreflight(context.Context, string) (etcdstore.ExternalRemovalReleasePreflight, error)
	}); ok && operation.Action == operator.ReconcileExternal {
		observed, readErr := preflightReader.ReadExternalRemovalReleasePreflight(ctx, operation.ID)
		if readErr != nil && !errors.Is(readErr, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, readErr
		}
		if readErr == nil {
			e := observed.Evidence
			if backendErr != nil || terminalErr != nil || signedAdmission == nil || view.ApprovalRequest == nil ||
				observed.SchemaVersion != "norn.external-removal-release-preflight-observation/v1" || observed.OperationID != operation.ID ||
				observed.TargetID != operation.TargetID || observed.PlanDigest != operation.Plan.Digest || observed.FenceGeneration != marker.FenceGeneration || observed.AuthorityEpoch != marker.AuthorityEpoch ||
				uuid.Validate(e.AttemptID) != nil || e.BindingSHA256 != backend.Evidence.BindingSHA256 || e.TerminalEvidenceSHA256 != terminal.Evidence.TerminalEvidenceSHA256 ||
				e.WriterGeneration != backend.Evidence.WriterGeneration || e.WriterHolder != backend.Evidence.WriterHolder || e.WriterKeySHA256 != view.ApprovalRequest.Binding.SpacesWriterKeySHA256 ||
				len(e.PreflightSHA256) != 64 || e.ObservedAt.IsZero() || e.ObservedAt.Before(backend.RecordedAt) || observed.RecordedAt.IsZero() ||
				!e.ExecutorIsolated || !e.WriterKeyAbsent || !e.NativeLockAbsent || !e.BackendFenceHeld || !e.TargetFenceHeld ||
				observed.AuthorizesApply || observed.AuthorizesRelease || observed.CredentialsRevoked {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.ReleasePreflightObservation = &fleetLifecycleReleasePreflightView{AttemptID: e.AttemptID, VisibleWritableKeyCount: e.VisibleWritableKeyCount, ObservedAt: e.ObservedAt,
				RecordedAt: observed.RecordedAt, WriterGeneration: e.WriterGeneration, ExecutorIsolatedAtObservation: true,
				WriterKeyAbsentAtObservation: true, NativeLockAbsentAtObservation: true, BackendFenceHeldAtObservation: true, TargetFenceHeldAtObservation: true}
		}
	}
	if handoffReader, ok := reader.(interface {
		ReadExternalRemovalHandoffObservation(context.Context, string) (etcdstore.ExternalRemovalHandoffObservation, error)
	}); ok && operation.Action == operator.ReconcileExternal {
		observed, readErr := handoffReader.ReadExternalRemovalHandoffObservation(ctx, operation.ID)
		if readErr != nil && !errors.Is(readErr, etcdstore.ErrNotFound) {
			return fleetLifecycleView{}, readErr
		}
		if readErr == nil {
			e := observed.Evidence
			historyReader, ok := reader.(interface {
				ReadExternalRemovalReleasePreflightAttempt(context.Context, string, string) (etcdstore.ExternalRemovalReleasePreflight, error)
			})
			if !ok {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			prior, priorErr := historyReader.ReadExternalRemovalReleasePreflightAttempt(ctx, operation.ID, e.InspectionAttemptID)
			if priorErr != nil || backendErr != nil || terminalErr != nil || operation.Plan == nil ||
				observed.SchemaVersion != "norn.external-removal-handoff-observation/v1" || observed.OperationID != operation.ID ||
				observed.TargetID != operation.TargetID || observed.PlanDigest != operation.Plan.Digest || observed.FenceGeneration != marker.FenceGeneration || observed.AuthorityEpoch != marker.AuthorityEpoch ||
				uuid.Validate(e.InspectionAttemptID) != nil || uuid.Validate(e.HandoffAttemptID) != nil || !fleetLifecycleHandoffSHA.MatchString(e.HandoffIntentSHA256) ||
				e.BindingSHA256 != backend.Evidence.BindingSHA256 || e.TerminalEvidenceSHA256 != terminal.Evidence.TerminalEvidenceSHA256 ||
				e.PostStateSHA256 != terminal.Evidence.PostStateSHA256 || e.PostBackendVersionID != terminal.Evidence.PostBackendVersionID ||
				e.WriterGeneration != backend.Evidence.WriterGeneration || e.WriterHolder != backend.Evidence.WriterHolder ||
				prior.Evidence.AttemptID != e.InspectionAttemptID || prior.Evidence.BindingSHA256 != e.BindingSHA256 ||
				prior.Evidence.WriterGeneration != e.WriterGeneration || prior.Evidence.WriterHolder != e.WriterHolder ||
				prior.Evidence.TerminalEvidenceSHA256 != e.TerminalEvidenceSHA256 || prior.AuthorizesRelease || prior.AuthorizesApply ||
				e.ObservedAt.IsZero() || e.ObservedAt.Before(prior.RecordedAt) || observed.RecordedAt.IsZero() ||
				observed.ReportedBy == "" || !e.BackendFenceHeld || observed.AuthorizesRelease || observed.AuthorizesApply {
				return fleetLifecycleView{}, etcdstore.ErrLifecycleReservationConflict
			}
			view.HandoffObservation = &fleetLifecycleHandoffObservationView{InspectionAttemptID: e.InspectionAttemptID, HandoffAttemptID: e.HandoffAttemptID,
				HandoffIntentSHA256: e.HandoffIntentSHA256, ObservedAt: e.ObservedAt, RecordedAt: observed.RecordedAt,
				WriterGeneration: e.WriterGeneration, BackendFenceHeldAtObservation: true}
		}
	}
	return view, nil
}

type FleetLifecycleWriter interface {
	lifecycleMarkerReader
	CreateSignedFleetLifecycleIntent(context.Context, etcdstore.LifecycleIntentRequest, store.OperationActor, store.AcceptanceAuditContext) (operator.Operation, bool, error)
}

// FleetLifecycleRequest records only an inert, signed intent. Planning,
// approval and execution remain separate, unavailable capabilities.
func FleetLifecycleRequest(writer FleetLifecycleWriter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		principal, ok := requireControlScope(w, r, ScopePlatformOperate)
		if !ok {
			return
		}
		actor, ok := lifecycleRequestActor(principal)
		if !ok {
			WriteControlProblem(w, r, http.StatusForbidden, "fleet_lifecycle_operator_required", "a non-CI managed operator credential is required")
			return
		}
		if !lifecycleRequestActorMatches(r, actor) {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_lifecycle_actor_changed", "the authenticated request identity changed; inspect the original request before retrying")
			return
		}
		var input struct {
			TargetID     string          `json:"targetId"`
			Action       operator.Action `json:"action"`
			SourceCommit string          `json:"sourceCommit"`
		}
		if err := decodeControlJSON(w, r, &input); err != nil {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_lifecycle_request", err.Error())
			return
		}
		if writer == nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_unavailable", "lifecycle storage is unavailable")
			return
		}
		audit := store.AcceptanceAuditContext{RequestReceiptID: uuid.NewString(), RequestID: middleware.GetReqID(r.Context()), CredentialID: principal.TokenID, DeviceID: principal.DeviceID, Source: "etcd-fleet-lifecycle", Scopes: append([]string(nil), principal.Scopes...)}
		request := etcdstore.LifecycleIntentRequest{TargetID: input.TargetID, Actor: actor.Subject, IdempotencyKey: r.Header.Get("Idempotency-Key"), Action: input.Action, SourceCommit: input.SourceCommit}
		operation, replayed, err := writer.CreateSignedFleetLifecycleIntent(r.Context(), request, actor, audit)
		if errors.Is(err, operator.ErrInvalid) {
			WriteControlProblem(w, r, http.StatusBadRequest, "invalid_fleet_lifecycle_request", "target, action, source revision or idempotency key is invalid")
			return
		}
		if errors.Is(err, etcdstore.ErrLifecycleIntentConflict) {
			WriteControlProblem(w, r, http.StatusConflict, "fleet_lifecycle_target_conflict", "target is not registered or the request conflicts")
			return
		}
		if err != nil {
			writeOperationAcceptanceError(w, r, err)
			return
		}
		view, err := lifecycleView(r.Context(), writer, operation)
		if err != nil {
			WriteControlProblem(w, r, http.StatusServiceUnavailable, "fleet_lifecycle_read_failed", "request may be recorded; lifecycle evidence could not be verified")
			return
		}
		view.Progress = lifecycleProgress(view)
		if len(r.Header.Values(lifecycleRequestActorHeader)) == 1 {
			view.RequestActorSHA256 = lifecycleRequestActorDigest(actor)
		}
		preventSensitiveResponseCaching(w)
		w.Header().Set("Location", "/api/v1/fleet/lifecycle/operations/"+operation.ID)
		if replayed {
			writeJSON(w, view)
		} else {
			writeJSONStatus(w, http.StatusCreated, view)
		}
	}
}
