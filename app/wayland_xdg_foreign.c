//go:build (linux || freebsd) && !nowayland
// +build linux freebsd
// +build !nowayland

#include <stdlib.h>
#include <stdint.h>
#include <string.h>
#include <wayland-client.h>
#include "wayland_xdg_foreign.h"

static const struct wl_interface gio_zxdg_exported_v1_interface;
static const struct wl_interface gio_zxdg_exported_v2_interface;

static const struct wl_interface *gio_xdg_foreign_v1_types[] = {
	NULL,
	&gio_zxdg_exported_v1_interface,
	&wl_surface_interface,
};

static const struct wl_interface *gio_xdg_foreign_v2_types[] = {
	NULL,
	&gio_zxdg_exported_v2_interface,
	&wl_surface_interface,
};

static const struct wl_message gio_zxdg_exporter_v1_requests[] = {
	{ "destroy", "", gio_xdg_foreign_v1_types + 0 },
	{ "export", "no", gio_xdg_foreign_v1_types + 1 },
};

static const struct wl_interface gio_zxdg_exporter_v1_interface = {
	"zxdg_exporter_v1", 1,
	2, gio_zxdg_exporter_v1_requests,
	0, NULL,
};

static const struct wl_message gio_zxdg_exported_v1_requests[] = {
	{ "destroy", "", gio_xdg_foreign_v1_types + 0 },
};

static const struct wl_message gio_zxdg_exported_v1_events[] = {
	{ "handle", "s", gio_xdg_foreign_v1_types + 0 },
};

static const struct wl_interface gio_zxdg_exported_v1_interface = {
	"zxdg_exported_v1", 1,
	1, gio_zxdg_exported_v1_requests,
	1, gio_zxdg_exported_v1_events,
};

static const struct wl_message gio_zxdg_exporter_v2_requests[] = {
	{ "destroy", "", gio_xdg_foreign_v2_types + 0 },
	{ "export_toplevel", "no", gio_xdg_foreign_v2_types + 1 },
};

static const struct wl_interface gio_zxdg_exporter_v2_interface = {
	"zxdg_exporter_v2", 1,
	2, gio_zxdg_exporter_v2_requests,
	0, NULL,
};

static const struct wl_message gio_zxdg_exported_v2_requests[] = {
	{ "destroy", "", gio_xdg_foreign_v2_types + 0 },
};

static const struct wl_message gio_zxdg_exported_v2_events[] = {
	{ "handle", "s", gio_xdg_foreign_v2_types + 0 },
};

static const struct wl_interface gio_zxdg_exported_v2_interface = {
	"zxdg_exported_v2", 1,
	1, gio_zxdg_exported_v2_requests,
	1, gio_zxdg_exported_v2_events,
};

struct gio_wl_export {
	struct wl_event_queue *queue;
	struct wl_registry *registry;
	struct wl_proxy *exporter;
	struct wl_proxy *exported;
	uint32_t v1_name;
	uint32_t v2_name;
	char *handle;
};

static void gio_wl_export_global(void *data, struct wl_registry *reg, uint32_t name, const char *interface, uint32_t version) {
	struct gio_wl_export *st = data;
	if (strcmp(interface, "zxdg_exporter_v2") == 0) {
		st->v2_name = name;
	} else if (strcmp(interface, "zxdg_exporter_v1") == 0) {
		st->v1_name = name;
	}
}

static void gio_wl_export_global_remove(void *data, struct wl_registry *reg, uint32_t name) {
}

static const struct wl_registry_listener gio_wl_export_registry_listener = {
	gio_wl_export_global,
	gio_wl_export_global_remove,
};

static void gio_wl_export_handle(void *data, struct wl_proxy *exported, const char *handle) {
	struct gio_wl_export *st = data;
	if (st->handle == NULL && handle != NULL) {
		st->handle = strdup(handle);
	}
}

static void (*const gio_wl_exported_listener[])(void) = {
	(void (*)(void))gio_wl_export_handle,
};

static void gio_wl_export_destroy(struct gio_wl_export *st) {
	if (st->exported != NULL) {
		wl_proxy_marshal(st->exported, 0);
		wl_proxy_destroy(st->exported);
	}
	if (st->exporter != NULL) {
		wl_proxy_marshal(st->exporter, 0);
		wl_proxy_destroy(st->exporter);
	}
	if (st->registry != NULL) {
		wl_registry_destroy(st->registry);
	}
	if (st->queue != NULL) {
		wl_event_queue_destroy(st->queue);
	}
	free(st->handle);
	free(st);
}

char *gio_wl_export_surface(struct wl_display *dpy, struct wl_surface *surf, void **state) {
	*state = NULL;
	if (dpy == NULL || surf == NULL) {
		return NULL;
	}
	struct gio_wl_export *st = calloc(1, sizeof(*st));
	if (st == NULL) {
		return NULL;
	}
	st->queue = wl_display_create_queue(dpy);
	struct wl_display *wrapper = st->queue != NULL ? wl_proxy_create_wrapper(dpy) : NULL;
	if (wrapper == NULL) {
		gio_wl_export_destroy(st);
		return NULL;
	}
	wl_proxy_set_queue((struct wl_proxy *)wrapper, st->queue);
	st->registry = wl_display_get_registry(wrapper);
	wl_proxy_wrapper_destroy(wrapper);
	if (st->registry == NULL) {
		gio_wl_export_destroy(st);
		return NULL;
	}
	wl_registry_add_listener(st->registry, &gio_wl_export_registry_listener, st);
	if (wl_display_roundtrip_queue(dpy, st->queue) < 0 || (st->v1_name == 0 && st->v2_name == 0)) {
		gio_wl_export_destroy(st);
		return NULL;
	}
	const struct wl_interface *exporter_iface = &gio_zxdg_exporter_v1_interface;
	const struct wl_interface *exported_iface = &gio_zxdg_exported_v1_interface;
	uint32_t name = st->v1_name;
	if (st->v2_name != 0) {
		exporter_iface = &gio_zxdg_exporter_v2_interface;
		exported_iface = &gio_zxdg_exported_v2_interface;
		name = st->v2_name;
	}
	st->exporter = wl_registry_bind(st->registry, name, exporter_iface, 1);
	if (st->exporter == NULL) {
		gio_wl_export_destroy(st);
		return NULL;
	}
	st->exported = wl_proxy_marshal_constructor(st->exporter, 1, exported_iface, NULL, surf);
	if (st->exported == NULL) {
		gio_wl_export_destroy(st);
		return NULL;
	}
	wl_proxy_add_listener(st->exported, (void (**)(void))gio_wl_exported_listener, st);
	if (wl_display_roundtrip_queue(dpy, st->queue) < 0 || st->handle == NULL) {
		gio_wl_export_destroy(st);
		wl_display_flush(dpy);
		return NULL;
	}
	*state = st;
	return strdup(st->handle);
}

void gio_wl_export_release(struct wl_display *dpy, void *state) {
	if (state == NULL) {
		return;
	}
	gio_wl_export_destroy(state);
	if (dpy != NULL) {
		wl_display_flush(dpy);
	}
}
