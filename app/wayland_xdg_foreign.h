#ifndef GIO_WAYLAND_XDG_FOREIGN_H
#define GIO_WAYLAND_XDG_FOREIGN_H

#include <wayland-client.h>

char *gio_wl_export_surface(struct wl_display *dpy, struct wl_surface *surf, void **state);
void gio_wl_export_release(struct wl_display *dpy, void *state);

#endif
