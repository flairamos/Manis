//go:build !windows

package input

import "errors"

var errUnsupported = errors.New("input injection is only implemented on Windows")

type Injector struct{}

func New() *Injector                                 { return &Injector{} }
func (i *Injector) MouseMove(float64, float64) error { return errUnsupported }
func (i *Injector) MouseButton(int, bool) error      { return errUnsupported }
func (i *Injector) MouseWheel(int) error             { return errUnsupported }
func (i *Injector) KeyDown(string, string) error     { return errUnsupported }
func (i *Injector) KeyUp(string, string) error       { return errUnsupported }
func (i *Injector) Text(string) error                { return errUnsupported }
