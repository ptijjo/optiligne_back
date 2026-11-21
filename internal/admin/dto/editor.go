package dto

import "github.com/ptijjo/optiligne_back/internal/guidance/dto"

// EditorStop est un arrêt éditable (WGS84).
type EditorStop struct {
	StopID       string  `json:"stopId"`
	Name         string  `json:"name"`
	Sequence     int     `json:"sequence"`
	Lat          float64 `json:"lat"`
	Lng          float64 `json:"lng"`
	ArrivalSec   int     `json:"arrivalSec"`
	DepartureSec int     `json:"departureSec"`
}

// StopHit est un résultat de recherche d'arrêt GTFS.
type StopHit struct {
	StopID string  `json:"stopId"`
	Name   string  `json:"name"`
	Lat    float64 `json:"lat"`
	Lng    float64 `json:"lng"`
}

// Waypoint est un point de passage (hors arrêt GTFS).
type Waypoint struct {
	Lat         float64 `json:"lat"`
	Lng         float64 `json:"lng"`
	AfterStopID string  `json:"afterStopId,omitempty"`
}

// Draft est l'état éditeur d'une ligne.
type Draft struct {
	RouteID     string         `json:"routeId"`
	ShortName   string         `json:"shortName"`
	LongName    string         `json:"longName"`
	RouteType   int            `json:"routeType"`
	TripID      string         `json:"tripId"`
	ShapeID     string         `json:"shapeId"`
	FeedID      string         `json:"-"`
	FeedVersion string         `json:"feedVersion"`
	Shape       dto.LineString `json:"shape"`
	Stops       []EditorStop   `json:"stops"`
}

// PatchRouteTypeRequest change le type GTFS d'une ligne.
type PatchRouteTypeRequest struct {
	RouteType    int    `json:"routeType"`
	OperatorCode string `json:"operatorCode" binding:"required"`
	DepotCode    string `json:"depotCode" binding:"required"`
}

// PatchStopRequest déplace un arrêt.
type PatchStopRequest struct {
	StopID       string  `json:"stopId" binding:"required"`
	Lat          float64 `json:"lat"`
	Lng          float64 `json:"lng"`
	OperatorCode string  `json:"operatorCode" binding:"required"`
	DepotCode    string  `json:"depotCode" binding:"required"`
}

// RecalcRequest demande un tracé OSRM (preview).
type RecalcRequest struct {
	OperatorCode string       `json:"operatorCode" binding:"required"`
	DepotCode    string       `json:"depotCode" binding:"required"`
	TripID       string       `json:"tripId" binding:"required"`
	Stops        []EditorStop `json:"stops" binding:"required,min=2"`
	Waypoints    []Waypoint   `json:"waypoints"`
}

// RecalcResponse est un tracé non persisté.
type RecalcResponse struct {
	Shape dto.LineString `json:"shape"`
}

// MatchRequest demande un map matching OSRM sur le tracé actuel (preview).
type MatchRequest struct {
	OperatorCode string         `json:"operatorCode" binding:"required"`
	DepotCode    string         `json:"depotCode" binding:"required"`
	TripID       string         `json:"tripId" binding:"required"`
	Shape        dto.LineString `json:"shape" binding:"required"`
}

// SaveRequest persiste arrêts + shape.
type SaveRequest struct {
	OperatorCode string         `json:"operatorCode" binding:"required"`
	DepotCode    string         `json:"depotCode" binding:"required"`
	TripID       string         `json:"tripId" binding:"required"`
	Stops        []EditorStop   `json:"stops" binding:"required,min=2"`
	Shape        dto.LineString `json:"shape" binding:"required"`
}

// SaveResponse confirme la sync GTFS / mobile.
type SaveResponse struct {
	FeedVersion string `json:"feedVersion"`
	Message     string `json:"message"`
}

// CreateRouteRequest crée une ligne (géo + calendrier + courses).
type CreateRouteRequest struct {
	OperatorCode string             `json:"operatorCode" binding:"required"`
	DepotCode    string             `json:"depotCode" binding:"required"`
	ShortName    string             `json:"shortName" binding:"required"`
	LongName     string             `json:"longName" binding:"required"`
	RouteType    int                `json:"routeType"`
	Stops        []EditorStop       `json:"stops" binding:"required,min=2"`
	Shape        dto.LineString     `json:"shape" binding:"required"`
	Calendar     CreateCalendar     `json:"calendar"`
	Trips        []CreateTripTimes  `json:"trips"`
}

// CreateCalendar est un service GTFS (jours + période).
type CreateCalendar struct {
	Monday    bool   `json:"monday"`
	Tuesday   bool   `json:"tuesday"`
	Wednesday bool   `json:"wednesday"`
	Thursday  bool   `json:"thursday"`
	Friday    bool   `json:"friday"`
	Saturday  bool   `json:"saturday"`
	Sunday    bool   `json:"sunday"`
	StartDate string `json:"startDate"` // YYYYMMDD ou YYYY-MM-DD
	EndDate   string `json:"endDate"`
}

// CreateTripTimes est une course sur le calendrier (horaires par arrêt, ordre = stops).
type CreateTripTimes struct {
	Headsign    string `json:"headsign"`
	ArrivalSecs []int  `json:"arrivalSecs"`
}

// CreateRouteResponse renvoie les ids pour ouvrir l'éditeur.
type CreateRouteResponse struct {
	RouteID     string `json:"routeId"`
	TripID      string `json:"tripId"`
	FeedVersion string `json:"feedVersion"`
	Message     string `json:"message"`
}

// TimedStop est un arrêt avec horaires (secondes depuis minuit service).
type TimedStop struct {
	StopID       string
	StopSequence int
	ArrivalSec   int
	DepartureSec int
	Name         string
	Lat          float64
	Lng          float64
}

// PatchTripStopTimesRequest met à jour les horaires d'une course.
type PatchTripStopTimesRequest struct {
	OperatorCode string              `json:"operatorCode" binding:"required"`
	DepotCode    string              `json:"depotCode" binding:"required"`
	Stops        []TripStopTimePatch `json:"stops" binding:"required,min=2"`
}

// TripStopTimePatch est un horaire d'arrêt (arrivée = départ en V1).
type TripStopTimePatch struct {
	StopID       string `json:"stopId" binding:"required"`
	Sequence     int    `json:"sequence" binding:"required"`
	ArrivalSec   int    `json:"arrivalSec"`
	DepartureSec int    `json:"departureSec"`
}

// PatchTripStopTimesResponse confirme la sync GTFS / mobile.
type PatchTripStopTimesResponse struct {
	FeedVersion string `json:"feedVersion"`
	Message     string `json:"message"`
}
