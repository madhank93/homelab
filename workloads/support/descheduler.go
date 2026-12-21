package support

import (
	"github.com/aws/constructs-go/constructs/v10"
	"github.com/aws/jsii-runtime-go"
	"github.com/cdk8s-team/cdk8s-core-go/cdk8s/v2"
	"github.com/madhank93/homelab/config"
)

// deschedulerProtectedNamespaces hold single-replica stateful or node-bound pods
// that must never be moved by the descheduler.
var deschedulerProtectedNamespaces = []string{
	"kube-system", "longhorn", "longhorn-system", "openbao", "n8n", "harbor", "cnpg-system", "cnpg-operator",
	"netbird", "ollama", "cs2", "adguard",
}

// NewDeschedulerChart deploys the Kubernetes descheduler, which evicts pods from
// over-requested nodes so the scheduler can spread them across the workers.
// dryRun logs the evictions it would make without making them.
func NewDeschedulerChart(scope constructs.Construct, id string, namespace string, dryRun bool) cdk8s.Chart {
	chart := cdk8s.NewChart(scope, jsii.String(id), &cdk8s.ChartProps{
		Namespace: jsii.String(namespace),
	})

	values := map[string]any{
		"kind":                 "Deployment",
		"deschedulingInterval": "10m",
		"replicas":             1,
		"cmdOptions":           map[string]any{"dry-run": dryRun},
		"resources": map[string]any{
			"limits":   map[string]any{"cpu": "200m", "memory": "256Mi"},
			"requests": map[string]any{"cpu": "20m", "memory": "64Mi"},
		},
		"deschedulerPolicy": map[string]any{
			"profiles": []map[string]any{{
				"name": "default",
				"pluginConfig": []map[string]any{
					{"name": "DefaultEvictor", "args": map[string]any{
						// Pods with local storage and system-critical pods stay protected
						// by default; PVC pods are added so no volume detaches.
						"podProtections": map[string]any{"extraEnabled": []string{"PodsWithPVC"}},
						// Never evict a pod that has nowhere else to land.
						"nodeFit": true,
						"namespaceLabelSelector": map[string]any{
							"matchExpressions": []map[string]any{{
								"key":      "kubernetes.io/metadata.name",
								"operator": "NotIn",
								"values":   deschedulerProtectedNamespaces,
							}},
						},
					}},
					{"name": "LowNodeUtilization", "args": map[string]any{
						// Absolute, not deviation, thresholds: requests are still skewed
						// against real usage, so relative balancing would chase noise.
						"useDeviationThresholds": false,
						"thresholds":             map[string]any{"cpu": 20, "memory": 20, "pods": 20},
						"targetThresholds":       map[string]any{"cpu": 60, "memory": 60, "pods": 60},
						"evictionLimits":         map[string]any{"node": 5},
					}},
					{"name": "RemovePodsViolatingTopologySpreadConstraint", "args": map[string]any{
						"constraints": []string{"DoNotSchedule", "ScheduleAnyway"},
					}},
					// Clears scan pods that failed and were never cleaned up.
					{"name": "RemoveFailedPods", "args": map[string]any{"minPodLifetimeSeconds": 3600}},
				},
				"plugins": map[string]any{
					"balance": map[string]any{"enabled": []string{
						"LowNodeUtilization", "RemovePodsViolatingTopologySpreadConstraint",
					}},
					"deschedule": map[string]any{"enabled": []string{"RemoveFailedPods"}},
				},
			}},
		},
	}

	descheduler := config.HelmChart("descheduler")
	cdk8s.NewHelm(chart, jsii.String("descheduler"), &cdk8s.HelmProps{
		Chart:       jsii.String("descheduler"),
		Repo:        jsii.String(descheduler.Repo),
		Version:     jsii.String(descheduler.Version),
		ReleaseName: jsii.String("descheduler"),
		Namespace:   jsii.String(namespace),
		Values:      &values,
	})

	return chart
}
