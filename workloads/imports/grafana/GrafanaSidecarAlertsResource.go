package grafana


type GrafanaSidecarAlertsResource string

const (
	// configmap.
	GrafanaSidecarAlertsResource_CONFIGMAP GrafanaSidecarAlertsResource = "CONFIGMAP"
	// secret.
	GrafanaSidecarAlertsResource_SECRET GrafanaSidecarAlertsResource = "SECRET"
	// both.
	GrafanaSidecarAlertsResource_BOTH GrafanaSidecarAlertsResource = "BOTH"
)

