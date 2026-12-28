package identity

import (
	"context"
	"errors"
	"time"

	"github.com/QuantumNous/new-api/essera/records"
	"github.com/QuantumNous/new-api/model"
	"gorm.io/gorm"
)

// ConfirmedFor is how long after proving themselves a person may change their customer's billing.
const ConfirmedFor = 15 * time.Minute

// Confirmed is true when the person behind the session proved themselves within ConfirmedFor.
func Confirmed(sessionID string, userID int, now time.Time) (bool, error) {
	if sessionID == "" {
		return false, nil
	}
	var row records.CognitoSession
	err := model.DB.Where("session_id = ? AND user_id = ?", sessionID, userID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return row.SignedInAt != nil && now.Sub(*row.SignedInAt) < ConfirmedFor, nil
}

// Confirm takes a completed sign-in as the session's person proving themselves again. Another
// person's sign-in confirms nothing and is revoked. The session goes on with the new Cognito
// refresh token, and the one it had is revoked.
func Confirm(ctx context.Context, sessionID string, userID int, outcome *Outcome, now time.Time) error {
	var row records.CognitoSession
	err := model.DB.Where("session_id = ? AND user_id = ?", sessionID, userID).First(&row).Error
	if err != nil || row.Sub != outcome.Sub {
		revoke(ctx, sessionID, outcome.RefreshToken)
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		return ErrSignInFailed
	}
	sealed, err := seal(outcome.RefreshToken)
	if err != nil {
		return err
	}
	if err := model.DB.Model(&records.CognitoSession{}).Where("session_id = ?", sessionID).
		Updates(map[string]any{"refresh_token": sealed, "updated_at": now.UTC(), "signed_in_at": now.UTC()}).Error; err != nil {
		return err
	}
	if previous, err := open(row.RefreshToken); err == nil {
		revoke(ctx, sessionID, previous)
	}
	return nil
}
