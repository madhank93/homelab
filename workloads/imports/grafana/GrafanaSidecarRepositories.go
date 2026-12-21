package grafana


type GrafanaSidecarRepositories struct {
	// Values that are not available in values.schema.json will not be code generated. You can add such values to this property.
	AdditionalValues *map[string]interface{} `field:"optional" json:"additionalValues" yaml:"additionalValues"`
	ApiNamespace *string `field:"optional" json:"apiNamespace" yaml:"apiNamespace"`
	ApiSkipTlsVerify *bool `field:"optional" json:"apiSkipTlsVerify" yaml:"apiSkipTlsVerify"`
	ApiTimeout *float64 `field:"optional" json:"apiTimeout" yaml:"apiTimeout"`
	ApiUrl *string `field:"optional" json:"apiUrl" yaml:"apiUrl"`
	Enabled *bool `field:"optional" json:"enabled" yaml:"enabled"`
	Env interface{} `field:"optional" json:"env" yaml:"env"`
	EnvValueFrom interface{} `field:"optional" json:"envValueFrom" yaml:"envValueFrom"`
	ExtraMounts *[]interface{} `field:"optional" json:"extraMounts" yaml:"extraMounts"`
	HealthPort *float64 `field:"optional" json:"healthPort" yaml:"healthPort"`
	Label *string `field:"optional" json:"label" yaml:"label"`
	LabelValue *string `field:"optional" json:"labelValue" yaml:"labelValue"`
	Resource GrafanaSidecarRepositoriesResource `field:"optional" json:"resource" yaml:"resource"`
	ResourceName *string `field:"optional" json:"resourceName" yaml:"resourceName"`
	SearchNamespace interface{} `field:"optional" json:"searchNamespace" yaml:"searchNamespace"`
	SizeLimit interface{} `field:"optional" json:"sizeLimit" yaml:"sizeLimit"`
	WatchMethod GrafanaSidecarRepositoriesWatchMethod `field:"optional" json:"watchMethod" yaml:"watchMethod"`
}

