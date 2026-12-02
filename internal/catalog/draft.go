package catalog

import (
	"context"
	"fmt"
)

// UpdateToDisabled atomically applies configuration and credential changes
// while making the final state disabled. It accepts either an enabled Backend
// or an existing disabled draft, advances exactly one revision, and performs
// no network I/O.
func (repository *Repository) UpdateToDisabled(
	ctx context.Context,
	backendID string,
	expectedRevision int64,
	input UpdateBackendInput,
	credential CredentialUpdate,
) (Backend, error) {
	if err := validateBackendFields(
		input.Name,
		input.BaseURL,
		input.ConfiguredProvider,
		input.EffectiveProvider,
		input.ProviderConfidence,
		false,
	); err != nil {
		return Backend{}, err
	}
	credentialMode, envelope, err := repository.prepareCredentialUpdate(backendID, credential)
	if err != nil {
		return Backend{}, err
	}

	tx, current, err := repository.beginMutation(ctx, backendID, expectedRevision)
	if err != nil {
		return Backend{}, err
	}
	defer tx.Rollback()
	if err := current.CheckCredentialDestination(input.BaseURL, credentialMode); err != nil {
		return Backend{}, err
	}
	changed := changedBackendFields(current, input)
	if current.Enabled {
		changed = append(changed, "enabled")
	}
	credentialChanged := credentialMode == CredentialReplace ||
		(credentialMode == CredentialClear && current.Credential.Configured)
	if credentialChanged {
		changed = append(changed, "credential")
	}
	if len(changed) == 0 {
		return Backend{}, ErrNoChanges
	}

	newRevision := current.Revision + 1
	now := repository.now().UTC().UnixMilli()
	if err := stageBackendRevision(ctx, tx, backendID, expectedRevision, newRevision, input, now, ""); err != nil {
		return Backend{}, err
	}
	if credentialChanged {
		switch credentialMode {
		case CredentialReplace:
			if err := upsertCredential(ctx, tx, backendID, *envelope, now); err != nil {
				return Backend{}, err
			}
		case CredentialClear:
			if _, err := tx.ExecContext(ctx, "DELETE FROM backend_credentials WHERE backend_id = ?", backendID); err != nil {
				return Backend{}, fmt.Errorf("clear Backend credential: %w", err)
			}
		}
	}

	connectionChanged := current.BaseURL != input.BaseURL ||
		current.ConfiguredProvider != input.ConfiguredProvider ||
		current.EffectiveProvider != input.EffectiveProvider || credentialChanged
	var auditReason HealthReasonCode
	if current.Enabled {
		auditReason = ReasonBackendDisabled
		if err := resetHealth(ctx, tx, backendID, false, newRevision, now, ReasonBackendDisabled); err != nil {
			return Backend{}, err
		}
	} else if connectionChanged {
		reason := ReasonConfigurationChanged
		if credentialChanged && current.BaseURL == input.BaseURL &&
			current.ConfiguredProvider == input.ConfiguredProvider &&
			current.EffectiveProvider == input.EffectiveProvider {
			reason = ReasonCredentialChanged
		}
		auditReason = reason
		if err := resetHealth(ctx, tx, backendID, false, newRevision, now, reason); err != nil {
			return Backend{}, err
		}
	} else if err := advanceHealthRevision(ctx, tx, backendID, newRevision, now); err != nil {
		return Backend{}, err
	}
	if err := repository.runHook(ctx, tx, Mutation{
		Kind: MutationUpdateToDisabled, BackendID: backendID, Revision: newRevision,
		ChangedFields: changed, ReasonCode: auditReason,
	}); err != nil {
		return Backend{}, err
	}
	return commitAndRead(ctx, tx, backendID, false, "disabled Backend draft update")
}

// UpdateDisabledDraft is retained as a source-compatible name for callers
// that only managed disabled drafts. Its semantics now also support the atomic
// enabled-to-disabled PATCH required by the management API.
func (repository *Repository) UpdateDisabledDraft(
	ctx context.Context,
	backendID string,
	expectedRevision int64,
	input UpdateBackendInput,
	credential CredentialUpdate,
) (Backend, error) {
	return repository.UpdateToDisabled(ctx, backendID, expectedRevision, input, credential)
}
