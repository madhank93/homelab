package grafana


type GrafanaSidecarRepositoriesResource string

const (
	// configmap.
	GrafanaSidecarRepositoriesResource_CONFIGMAP GrafanaSidecarRepositoriesResource = "CONFIGMAP"
	// secret.
	GrafanaSidecarRepositoriesResource_SECRET GrafanaSidecarRepositoriesResource = "SECRET"
	// both.
	GrafanaSidecarRepositoriesResource_BOTH GrafanaSidecarRepositoriesResource = "BOTH"
)

