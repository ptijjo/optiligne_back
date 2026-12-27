package publications

import "errors"

var (
	ErrInvalidSourceReview   = errors.New("invalid source review")
	ErrNetworkNotFound       = errors.New("network not found")
	ErrSourceNotFound        = errors.New("source not found")
	ErrNotOfficialSource     = errors.New("not an official source")
	ErrActiveSource          = errors.New("source is active")
	ErrChecksumConflict      = errors.New("source checksum conflict")
	ErrSourceAlreadyReviewed = errors.New("source already reviewed")
)
