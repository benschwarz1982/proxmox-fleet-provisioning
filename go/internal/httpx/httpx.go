// Package httpx holds HTTP helpers shared by the iLO, Blob and release code.
package httpx

import (
	"errors"
	"net/url"
)

// Redact drops the URL from a *url.Error: blob URLs carry the SAS token or
// are anonymous download links, and logs may be public.
func Redact(err error) error {
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return ue.Err
	}
	return err
}
