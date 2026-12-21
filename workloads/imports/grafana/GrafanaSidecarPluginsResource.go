package grafana


type GrafanaSidecarPluginsResource string

const (
	// configmap.
	GrafanaSidecarPluginsResource_CONFIGMAP GrafanaSidecarPluginsResource = "CONFIGMAP"
	// secret.
	GrafanaSidecarPluginsResource_SECRET GrafanaSidecarPluginsResource = "SECRET"
	// both.
	GrafanaSidecarPluginsResource_BOTH GrafanaSidecarPluginsResource = "BOTH"
)

