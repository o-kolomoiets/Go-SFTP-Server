// SPDX-License-Identifier: Apache-2.0

//go:build !linux && !darwin && !freebsd && !netbsd

package vfs

import (
	"errors"
	"os"
)

func getxattr(*os.File, string) (string, error) { return "", errors.ErrUnsupported }
func setxattr(*os.File, string, string) error   { return errors.ErrUnsupported }
func removexattr(*os.File, string) error        { return errors.ErrUnsupported }
