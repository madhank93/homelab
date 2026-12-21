package grafana


// Configure Gateway API ListenerSet resources for the chart.
//
// ListenerSet allows attaching additional listeners to an existing Gateway. More listener sets can be added by adding a dictionary key like the 'main' entry. The default apiVersion requires Gateway API v1.5.0 or later with ListenerSet support. The parent Gateway must permit attachment through allowedListeners. See the [Gateway API ListenerSet documentation](https://gateway-api.sigs.k8s.io/reference/api-types/listenerset/).
type GrafanaListenerSet struct {
	// Values that are not available in values.schema.json will not be code generated. You can add such values to this property.
	AdditionalValues *map[string]interface{} `field:"optional" json:"additionalValues" yaml:"additionalValues"`
	Main *GrafanaListenerSetMain `field:"optional" json:"main" yaml:"main"`
}

