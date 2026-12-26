package models

import "time"

// Network représente un réseau de transport indépendant.
type Network struct {
	ID       string `gorm:"primaryKey;size:32"`
	Code     string `gorm:"size:64;not null;uniqueIndex:ux_networks_code"`
	Name     string `gorm:"size:255;not null"`
	Timezone string `gorm:"size:64;not null"`
	Enabled  bool   `gorm:"not null"`

	CreatedAt time.Time `gorm:"autoCreateTime"`
	UpdatedAt time.Time `gorm:"autoUpdateTime"`
}

func (Network) TableName() string {
	return "networks"
}
