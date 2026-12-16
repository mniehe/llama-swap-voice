//go:build !preview

package main

import "net/http"

func previewDefaults() (ServiceConfig, bool, error)              { return ServiceConfig{}, false, nil }
func previewPrepare(_ []string) (bool, error)                    { return false, nil }
func activatePreview()                                           {}
func previewBound(err error) error                               { return err }
func previewHTTPHandler(next http.Handler) (http.Handler, error) { return next, nil }
