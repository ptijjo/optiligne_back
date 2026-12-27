package publications

import (
	"strings"
	"unicode/utf8"

	"gorm.io/gorm"
)

type Repository struct {
	db *gorm.DB
}

func NewRepository(db *gorm.DB) *Repository {
	return &Repository{db: db}
}

func validIdentifier(value string, maxLength int) bool {
	return value != "" &&
		utf8.ValidString(value) &&
		strings.TrimSpace(value) == value &&
		!strings.ContainsRune(value, 0) &&
		utf8.RuneCountInString(value) <= maxLength
}

func lockNetwork(tx *gorm.DB, networkID string) error {
	var id string

	result := tx.Raw(`
        SELECT id FROM networks
        WHERE id = ?
        FOR UPDATE
    `, networkID).Scan(&id)

	if result.Error != nil {
		return result.Error
	}

	if result.RowsAffected != 1 {
		return ErrNetworkNotFound
	}

	return nil
}
