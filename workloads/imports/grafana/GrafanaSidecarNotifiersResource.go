package grafana


type GrafanaSidecarNotifiersResource string

const (
	// configmap.
	GrafanaSidecarNotifiersResource_CONFIGMAP GrafanaSidecarNotifiersResource = "CONFIGMAP"
	// secret.
	GrafanaSidecarNotifiersResource_SECRET GrafanaSidecarNotifiersResource = "SECRET"
	// both.
	GrafanaSidecarNotifiersResource_BOTH GrafanaSidecarNotifiersResource = "BOTH"
)

