// grafana
package grafana

import (
	"reflect"

	_jsii_ "github.com/aws/jsii-runtime-go/runtime"
)

func init() {
	_jsii_.RegisterClass(
		"grafana.Grafana",
		reflect.TypeOf((*Grafana)(nil)).Elem(),
		[]_jsii_.Member{
			_jsii_.MemberProperty{JsiiProperty: "helm", GoGetter: "Helm"},
			_jsii_.MemberProperty{JsiiProperty: "node", GoGetter: "Node"},
			_jsii_.MemberMethod{JsiiMethod: "toString", GoMethod: "ToString"},
			_jsii_.MemberMethod{JsiiMethod: "with", GoMethod: "With"},
		},
		func() interface{} {
			j := jsiiProxy_Grafana{}
			_jsii_.InitJsiiProxy(&j.Type__constructsConstruct)
			return &j
		},
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaAdmin",
		reflect.TypeOf((*GrafanaAdmin)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaAutoscaling",
		reflect.TypeOf((*GrafanaAutoscaling)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaDownloadDashboards",
		reflect.TypeOf((*GrafanaDownloadDashboards)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaDownloadDashboardsImage",
		reflect.TypeOf((*GrafanaDownloadDashboardsImage)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaGoMemLimit",
		reflect.TypeOf((*GrafanaGoMemLimit)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaImage",
		reflect.TypeOf((*GrafanaImage)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaImageRenderer",
		reflect.TypeOf((*GrafanaImageRenderer)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaImageRendererAutoscaling",
		reflect.TypeOf((*GrafanaImageRendererAutoscaling)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaImageRendererImage",
		reflect.TypeOf((*GrafanaImageRendererImage)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaImageRendererNetworkPolicy",
		reflect.TypeOf((*GrafanaImageRendererNetworkPolicy)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaImageRendererService",
		reflect.TypeOf((*GrafanaImageRendererService)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaImageRendererServiceMonitor",
		reflect.TypeOf((*GrafanaImageRendererServiceMonitor)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaIngress",
		reflect.TypeOf((*GrafanaIngress)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaInitChownData",
		reflect.TypeOf((*GrafanaInitChownData)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaInitChownDataImage",
		reflect.TypeOf((*GrafanaInitChownDataImage)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaLdap",
		reflect.TypeOf((*GrafanaLdap)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaListenerSet",
		reflect.TypeOf((*GrafanaListenerSet)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaListenerSetMain",
		reflect.TypeOf((*GrafanaListenerSetMain)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaNetworkPolicy",
		reflect.TypeOf((*GrafanaNetworkPolicy)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaNetworkPolicyEgress",
		reflect.TypeOf((*GrafanaNetworkPolicyEgress)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaNetworkPolicyNatsCluster",
		reflect.TypeOf((*GrafanaNetworkPolicyNatsCluster)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaPersistence",
		reflect.TypeOf((*GrafanaPersistence)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaPersistenceInMemory",
		reflect.TypeOf((*GrafanaPersistenceInMemory)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaProps",
		reflect.TypeOf((*GrafanaProps)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaRbac",
		reflect.TypeOf((*GrafanaRbac)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaRoute",
		reflect.TypeOf((*GrafanaRoute)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaRouteMain",
		reflect.TypeOf((*GrafanaRouteMain)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaRouteMainMatches",
		reflect.TypeOf((*GrafanaRouteMainMatches)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaRouteMainMatchesPath",
		reflect.TypeOf((*GrafanaRouteMainMatchesPath)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaService",
		reflect.TypeOf((*GrafanaService)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaServiceAccount",
		reflect.TypeOf((*GrafanaServiceAccount)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaServiceMonitor",
		reflect.TypeOf((*GrafanaServiceMonitor)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaSidecar",
		reflect.TypeOf((*GrafanaSidecar)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaSidecarAlerts",
		reflect.TypeOf((*GrafanaSidecarAlerts)(nil)).Elem(),
	)
	_jsii_.RegisterEnum(
		"grafana.GrafanaSidecarAlertsResource",
		reflect.TypeOf((*GrafanaSidecarAlertsResource)(nil)).Elem(),
		map[string]interface{}{
			"CONFIGMAP": GrafanaSidecarAlertsResource_CONFIGMAP,
			"SECRET": GrafanaSidecarAlertsResource_SECRET,
			"BOTH": GrafanaSidecarAlertsResource_BOTH,
		},
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaSidecarDashboards",
		reflect.TypeOf((*GrafanaSidecarDashboards)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaSidecarDashboardsProvider",
		reflect.TypeOf((*GrafanaSidecarDashboardsProvider)(nil)).Elem(),
	)
	_jsii_.RegisterEnum(
		"grafana.GrafanaSidecarDashboardsResource",
		reflect.TypeOf((*GrafanaSidecarDashboardsResource)(nil)).Elem(),
		map[string]interface{}{
			"CONFIGMAP": GrafanaSidecarDashboardsResource_CONFIGMAP,
			"SECRET": GrafanaSidecarDashboardsResource_SECRET,
			"BOTH": GrafanaSidecarDashboardsResource_BOTH,
		},
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaSidecarDatasources",
		reflect.TypeOf((*GrafanaSidecarDatasources)(nil)).Elem(),
	)
	_jsii_.RegisterEnum(
		"grafana.GrafanaSidecarDatasourcesResource",
		reflect.TypeOf((*GrafanaSidecarDatasourcesResource)(nil)).Elem(),
		map[string]interface{}{
			"CONFIGMAP": GrafanaSidecarDatasourcesResource_CONFIGMAP,
			"SECRET": GrafanaSidecarDatasourcesResource_SECRET,
			"BOTH": GrafanaSidecarDatasourcesResource_BOTH,
		},
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaSidecarImage",
		reflect.TypeOf((*GrafanaSidecarImage)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaSidecarNotifiers",
		reflect.TypeOf((*GrafanaSidecarNotifiers)(nil)).Elem(),
	)
	_jsii_.RegisterEnum(
		"grafana.GrafanaSidecarNotifiersResource",
		reflect.TypeOf((*GrafanaSidecarNotifiersResource)(nil)).Elem(),
		map[string]interface{}{
			"CONFIGMAP": GrafanaSidecarNotifiersResource_CONFIGMAP,
			"SECRET": GrafanaSidecarNotifiersResource_SECRET,
			"BOTH": GrafanaSidecarNotifiersResource_BOTH,
		},
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaSidecarPlugins",
		reflect.TypeOf((*GrafanaSidecarPlugins)(nil)).Elem(),
	)
	_jsii_.RegisterEnum(
		"grafana.GrafanaSidecarPluginsResource",
		reflect.TypeOf((*GrafanaSidecarPluginsResource)(nil)).Elem(),
		map[string]interface{}{
			"CONFIGMAP": GrafanaSidecarPluginsResource_CONFIGMAP,
			"SECRET": GrafanaSidecarPluginsResource_SECRET,
			"BOTH": GrafanaSidecarPluginsResource_BOTH,
		},
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaSidecarRepositories",
		reflect.TypeOf((*GrafanaSidecarRepositories)(nil)).Elem(),
	)
	_jsii_.RegisterEnum(
		"grafana.GrafanaSidecarRepositoriesResource",
		reflect.TypeOf((*GrafanaSidecarRepositoriesResource)(nil)).Elem(),
		map[string]interface{}{
			"CONFIGMAP": GrafanaSidecarRepositoriesResource_CONFIGMAP,
			"SECRET": GrafanaSidecarRepositoriesResource_SECRET,
			"BOTH": GrafanaSidecarRepositoriesResource_BOTH,
		},
	)
	_jsii_.RegisterEnum(
		"grafana.GrafanaSidecarRepositoriesWatchMethod",
		reflect.TypeOf((*GrafanaSidecarRepositoriesWatchMethod)(nil)).Elem(),
		map[string]interface{}{
			"WATCH": GrafanaSidecarRepositoriesWatchMethod_WATCH,
			"SLEEP": GrafanaSidecarRepositoriesWatchMethod_SLEEP,
		},
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaSmtp",
		reflect.TypeOf((*GrafanaSmtp)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaTestFramework",
		reflect.TypeOf((*GrafanaTestFramework)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaTestFrameworkImage",
		reflect.TypeOf((*GrafanaTestFrameworkImage)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaValues",
		reflect.TypeOf((*GrafanaValues)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaVerticalPodAutoscaler",
		reflect.TypeOf((*GrafanaVerticalPodAutoscaler)(nil)).Elem(),
	)
	_jsii_.RegisterStruct(
		"grafana.GrafanaVerticalPodAutoscalerControlledResources",
		reflect.TypeOf((*GrafanaVerticalPodAutoscalerControlledResources)(nil)).Elem(),
	)
}
