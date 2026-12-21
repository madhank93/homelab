package grafana


type GrafanaNetworkPolicyNatsCluster struct {
	// Values that are not available in values.schema.json will not be code generated. You can add such values to this property.
	AdditionalValues *map[string]interface{} `field:"optional" json:"additionalValues" yaml:"additionalValues"`
	// Allow the embedded NATS cluster traffic between the Grafana pods of this release.
	//
	// Grafana 13.4+ runs an embedded NATS server in each pod when `[nats] enabled = true` is set in `grafana.ini`. The pods discover each other through the shared database and connect to each other's pod IP on the cluster port, so this is only useful with more than one replica and an external MySQL or PostgreSQL database. When true, an ingress rule (and an egress rule if `networkPolicy.egress.enabled` is true) allows the Grafana pods to reach each other on the NATS cluster port. Without NATS nothing listens there.
	Enabled *bool `field:"optional" json:"enabled" yaml:"enabled"`
	// NATS cluster port.
	//
	// Set it to `[nats] cluster_port` from `grafana.ini` when that is changed.
	Port *float64 `field:"optional" json:"port" yaml:"port"`
}

