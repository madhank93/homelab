package grafana


type GrafanaSidecarDatasourcesResource string

const (
	// configmap.
	GrafanaSidecarDatasourcesResource_CONFIGMAP GrafanaSidecarDatasourcesResource = "CONFIGMAP"
	// secret.
	GrafanaSidecarDatasourcesResource_SECRET GrafanaSidecarDatasourcesResource = "SECRET"
	// both.
	GrafanaSidecarDatasourcesResource_BOTH GrafanaSidecarDatasourcesResource = "BOTH"
)

