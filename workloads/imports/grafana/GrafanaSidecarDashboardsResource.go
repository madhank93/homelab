package grafana


type GrafanaSidecarDashboardsResource string

const (
	// configmap.
	GrafanaSidecarDashboardsResource_CONFIGMAP GrafanaSidecarDashboardsResource = "CONFIGMAP"
	// secret.
	GrafanaSidecarDashboardsResource_SECRET GrafanaSidecarDashboardsResource = "SECRET"
	// both.
	GrafanaSidecarDashboardsResource_BOTH GrafanaSidecarDashboardsResource = "BOTH"
)

