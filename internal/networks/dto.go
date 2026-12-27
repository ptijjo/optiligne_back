package networks

import "time"

type NetworkSummary struct {
	ID              string  `json:"id"`
	Code            string  `json:"code"`
	Name            string  `json:"name"`
	Timezone        string  `json:"timezone"`
	Enabled         bool    `json:"enabled"`
	VersionCount    int64   `json:"version_count"`
	ActiveVersionID *string `json:"active_version_id"`
}

type VersionSummary struct {
	ID          string    `json:"id"`
	NetworkID   string    `json:"network_id"`
	FeedVersion string    `json:"feed_version"`
	Publisher   string    `json:"publisher"`
	StartDate   string    `json:"start_date"`
	EndDate     string    `json:"end_date"`
	Active      bool      `json:"active"`
	CreatedAt   time.Time `json:"created_at"`

	RouteCount    int64 `json:"route_count"`
	TripCount     int64 `json:"trip_count"`
	StopCount     int64 `json:"stop_count"`
	StopTimeCount int64 `json:"stop_time_count"`
	ShapeCount    int64 `json:"shape_count"`
}
