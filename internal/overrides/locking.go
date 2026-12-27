package overrides

import (
	"context"

	"github.com/ptijjo/optiligne_back/internal/models"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// LockNetworkForUpdate doit être appelé dans une transaction.
//
// Toutes les opérations qui modifient les corrections d'un
// réseau doivent acquérir ce verrou avant les autres verrous.
func LockNetworkForUpdate(
	ctx context.Context,
	tx *gorm.DB,
	networkID string,
) error {
	var network models.Network

	return tx.WithContext(ctx).
		Clauses(clause.Locking{
			Strength: "UPDATE",
		}).
		Select("id").
		Where("id = ?", networkID).
		Take(&network).Error
}
