//go:build !unix

package tools

import "os"

func directTempPath(string) bool                    { return false }
func openTempTarget(string, bool) (*os.File, error) { return nil, os.ErrPermission }
