//go:build ((linux || freebsd) && nowayland) || openbsd

package app

func (e WaylandViewEvent) PortalHandle() (string, func()) {
	return "", func() {}
}

func (e WaylandViewEvent) TapKeyboard(tap *WaylandKeyboardTap) {}
