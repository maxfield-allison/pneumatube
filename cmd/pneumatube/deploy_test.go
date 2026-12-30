package main

import (
	"cmp"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/maxfield-allison/pneumatube/internal/config"
)

// These tests read the deployment examples as files. They hold the properties the examples
// exist to show, so an edit that drops one fails here instead of shipping.

// manifest is the part of a Kubernetes object the tests look at.
type manifest struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name   string            `yaml:"name"`
		Labels map[string]string `yaml:"labels"`
	} `yaml:"metadata"`
	Data       map[string]string `yaml:"data"`
	StringData map[string]string `yaml:"stringData"`
	Spec       struct {
		Template struct {
			Metadata struct {
				Labels map[string]string `yaml:"labels"`
			} `yaml:"metadata"`
			Spec podSpec `yaml:"spec"`
		} `yaml:"template"`
		Selector    yaml.Node     `yaml:"selector"`
		PodSelector labelSelector `yaml:"podSelector"`
		Ports       []struct {
			TargetPort yaml.Node `yaml:"targetPort"`
			Protocol   string    `yaml:"protocol"`
		} `yaml:"ports"`
		PolicyTypes []string `yaml:"policyTypes"`
		Ingress     []struct {
			From  []policyPeer `yaml:"from"`
			Ports []policyPort `yaml:"ports"`
		} `yaml:"ingress"`
		Egress []struct {
			To    []policyPeer `yaml:"to"`
			Ports []policyPort `yaml:"ports"`
		} `yaml:"egress"`
	} `yaml:"spec"`
}

type policyPeer struct {
	NamespaceSelector *labelSelector `yaml:"namespaceSelector"`
	PodSelector       *labelSelector `yaml:"podSelector"`
	IPBlock           *yaml.Node     `yaml:"ipBlock"`
}

type policyPort struct {
	Port     yaml.Node `yaml:"port"`
	Protocol string    `yaml:"protocol"`
}

type labelSelector struct {
	MatchLabels      map[string]string `yaml:"matchLabels"`
	MatchExpressions []struct {
		Key      string   `yaml:"key"`
		Operator string   `yaml:"operator"`
		Values   []string `yaml:"values"`
	} `yaml:"matchExpressions"`
}

func (s labelSelector) matches(labels map[string]string) bool {
	for key, want := range s.MatchLabels {
		if got, ok := labels[key]; !ok || got != want {
			return false
		}
	}
	for _, expression := range s.MatchExpressions {
		value, exists := labels[expression.Key]
		in := slices.Contains(expression.Values, value)
		switch expression.Operator {
		case "In":
			if !exists || !in {
				return false
			}
		case "NotIn":
			if exists && in {
				return false
			}
		case "Exists":
			if !exists {
				return false
			}
		case "DoesNotExist":
			if exists {
				return false
			}
		default:
			return false
		}
	}
	return true
}

type podSpec struct {
	AutomountServiceAccountToken *bool `yaml:"automountServiceAccountToken"`
	SecurityContext              struct {
		RunAsNonRoot   bool `yaml:"runAsNonRoot"`
		SeccompProfile struct {
			Type string `yaml:"type"`
		} `yaml:"seccompProfile"`
	} `yaml:"securityContext"`
	Containers []struct {
		Name  string `yaml:"name"`
		Ports []struct {
			Name          string `yaml:"name"`
			ContainerPort int    `yaml:"containerPort"`
			Protocol      string `yaml:"protocol"`
		} `yaml:"ports"`
		StartupProbe    probe `yaml:"startupProbe"`
		LivenessProbe   probe `yaml:"livenessProbe"`
		ReadinessProbe  probe `yaml:"readinessProbe"`
		SecurityContext struct {
			AllowPrivilegeEscalation *bool `yaml:"allowPrivilegeEscalation"`
			ReadOnlyRootFilesystem   bool  `yaml:"readOnlyRootFilesystem"`
			Capabilities             struct {
				Drop []string `yaml:"drop"`
			} `yaml:"capabilities"`
		} `yaml:"securityContext"`
		Resources struct {
			Limits   map[string]string `yaml:"limits"`
			Requests map[string]string `yaml:"requests"`
		} `yaml:"resources"`
	} `yaml:"containers"`
}

// probe is the part of a container probe the tests look at: where it asks, and how.
type probe struct {
	HTTPGet *struct {
		Path string `yaml:"path"`
		Port string `yaml:"port"`
	} `yaml:"httpGet"`
	TCPSocket *struct {
		Port string `yaml:"port"`
	} `yaml:"tcpSocket"`
}

// kubernetesManifests reads the files included in the base kustomization.
func kubernetesManifests(t *testing.T) []manifest {
	t.Helper()
	dir := "../../deploy/kubernetes"
	var kustomization struct {
		Resources        []string `yaml:"resources"`
		SecretGenerators []any    `yaml:"secretGenerator"`
	}
	if err := yaml.Unmarshal([]byte(readFile(t, filepath.Join(dir, "kustomization.yaml"))), &kustomization); err != nil {
		t.Fatal(err)
	}
	if len(kustomization.Resources) == 0 || len(kustomization.SecretGenerators) != 0 {
		t.Fatal("expected workload resources and no Secret generators")
	}

	var all []manifest
	for _, resource := range kustomization.Resources {
		file := filepath.Join(dir, resource)
		dec := yaml.NewDecoder(strings.NewReader(readFile(t, file)))
		for {
			var m manifest
			if err := dec.Decode(&m); errors.Is(err, io.EOF) {
				break
			} else if err != nil {
				t.Fatalf("%s: %v", file, err)
			}
			all = append(all, m)
		}
	}
	return all
}

func TestKubernetesServiceNamedPortsExistOnSelectedPods(t *testing.T) {
	all := kubernetesManifests(t)
	for _, m := range all {
		if m.Kind != "Service" {
			continue
		}
		var selector labelSelector
		if err := m.Spec.Selector.Decode(&selector.MatchLabels); err != nil {
			t.Fatalf("Service %s selector: %v", m.Metadata.Name, err)
		}
		pods := selectedDeployments(all, selector.matches)
		for _, port := range m.Spec.Ports {
			if port.TargetPort.Tag == "!!str" {
				checkNamedPort(t, "Service "+m.Metadata.Name, pods, port.TargetPort.Value, port.Protocol)
			}
		}
	}
}

func TestKubernetesNetworkPolicyNamedPortsExistOnDestinationPods(t *testing.T) {
	all := kubernetesManifests(t)
	var namespaceLabels map[string]string
	for _, m := range all {
		if m.Kind == "Namespace" {
			namespaceLabels = maps.Clone(m.Metadata.Labels)
			if namespaceLabels == nil {
				namespaceLabels = make(map[string]string)
			}
			namespaceLabels["kubernetes.io/metadata.name"] = m.Metadata.Name
		}
	}
	for _, m := range all {
		if m.Kind != "NetworkPolicy" {
			continue
		}
		for _, rule := range m.Spec.Ingress {
			pods := selectedDeployments(all, m.Spec.PodSelector.matches)
			checkPolicyPorts(t, m.Metadata.Name+" ingress", pods, rule.Ports)
		}
		for _, rule := range m.Spec.Egress {
			pods := selectedDeployments(all, func(labels map[string]string) bool {
				return len(rule.To) == 0 || slices.ContainsFunc(rule.To, func(peer policyPeer) bool {
					return peer.IPBlock == nil &&
						(peer.NamespaceSelector == nil || peer.NamespaceSelector.matches(namespaceLabels)) &&
						(peer.PodSelector == nil || peer.PodSelector.matches(labels))
				})
			})
			checkPolicyPorts(t, m.Metadata.Name+" egress", pods, rule.Ports)
		}
	}
}

func selectedDeployments(all []manifest, matches func(map[string]string) bool) []manifest {
	var selected []manifest
	for _, m := range all {
		if m.Kind == "Deployment" && matches(m.Spec.Template.Metadata.Labels) {
			selected = append(selected, m)
		}
	}
	return selected
}

func checkPolicyPorts(t *testing.T, owner string, pods []manifest, ports []policyPort) {
	t.Helper()
	for _, port := range ports {
		if port.Port.Tag == "!!str" {
			checkNamedPort(t, "NetworkPolicy "+owner, pods, port.Port.Value, port.Protocol)
		}
	}
}

func checkNamedPort(t *testing.T, owner string, pods []manifest, name, protocol string) {
	t.Helper()
	if len(pods) == 0 {
		t.Errorf("%s names port %q but selects no destination pods in the example", owner, name)
	}
	protocol = cmp.Or(protocol, "TCP")
	for _, m := range pods {
		found := false
		for _, container := range m.Spec.Template.Spec.Containers {
			for _, p := range container.Ports {
				found = found || (p.Name == name && cmp.Or(p.Protocol, "TCP") == protocol)
			}
		}
		if !found {
			t.Errorf("%s names port %q (%s), but Deployment %s has no such container port", owner, name, protocol, m.Metadata.Name)
		}
	}
}

func TestEveryKubernetesWorkloadIsHardenedLikeTheComposeContainers(t *testing.T) {
	deployments := 0
	for _, m := range kubernetesManifests(t) {
		if m.Kind != "Deployment" {
			continue
		}
		deployments++
		pod := m.Spec.Template.Spec
		t.Run(m.Metadata.Name, func(t *testing.T) {
			if !pod.SecurityContext.RunAsNonRoot || pod.SecurityContext.SeccompProfile.Type != "RuntimeDefault" {
				t.Errorf("pod security context = %+v, want runAsNonRoot and the RuntimeDefault seccomp profile", pod.SecurityContext)
			}
			if pod.AutomountServiceAccountToken == nil || *pod.AutomountServiceAccountToken {
				t.Error("the pod mounts a service account token, want automountServiceAccountToken: false")
			}
			if len(pod.Containers) != 1 {
				t.Fatalf("%d containers, want 1", len(pod.Containers))
			}
			c := pod.Containers[0]
			if c.SecurityContext.AllowPrivilegeEscalation == nil || *c.SecurityContext.AllowPrivilegeEscalation {
				t.Error("allowPrivilegeEscalation is not false")
			}
			if !c.SecurityContext.ReadOnlyRootFilesystem {
				t.Error("the root filesystem is not read-only")
			}
			if !slices.Equal(c.SecurityContext.Capabilities.Drop, []string{"ALL"}) {
				t.Errorf("dropped capabilities = %v, want [ALL]", c.SecurityContext.Capabilities.Drop)
			}
			for _, resource := range []string{"cpu", "memory"} {
				if c.Resources.Limits[resource] == "" || c.Resources.Requests[resource] == "" {
					t.Errorf("%s has no request and limit: %+v", resource, c.Resources)
				}
			}
		})
	}
	if deployments != 3 {
		t.Fatalf("%d deployments, want the dispatcher and two runners", deployments)
	}
}

// dispatcherManifest returns the dispatcher's Deployment.
func dispatcherManifest(t *testing.T) manifest {
	t.Helper()
	for _, m := range kubernetesManifests(t) {
		if m.Kind == "Deployment" && m.Metadata.Name == "dispatcher" {
			return m
		}
	}
	t.Fatal("no Deployment named dispatcher")
	return manifest{}
}

func TestKubernetesDispatcherProbesTheMetricsListenerOverHTTP(t *testing.T) {
	pod := dispatcherManifest(t).Spec.Template.Spec
	if len(pod.Containers) != 1 {
		t.Fatalf("%d containers, want 1", len(pod.Containers))
	}
	c := pod.Containers[0]

	var metricsPorts []int
	for _, p := range c.Ports {
		if p.Name == "metrics" {
			metricsPorts = append(metricsPorts, p.ContainerPort)
		}
	}
	if !slices.Equal(metricsPorts, []int{9464}) {
		t.Errorf("container ports named metrics = %v, want one, 9464", metricsPorts)
	}
	for name, tt := range map[string]struct {
		got  probe
		path string
	}{
		"startupProbe":   {c.StartupProbe, "/healthz"},
		"livenessProbe":  {c.LivenessProbe, "/healthz"},
		"readinessProbe": {c.ReadinessProbe, "/readyz"},
	} {
		if tt.got.TCPSocket != nil || tt.got.HTTPGet == nil || tt.got.HTTPGet.Path != tt.path || tt.got.HTTPGet.Port != "metrics" {
			t.Errorf("%s = %+v, want an HTTP GET of %s on the port named metrics", name, tt.got, tt.path)
		}
	}
}

func TestKubernetesDispatcherConfigurationOpensTheMetricsListenerOnThePortItProbes(t *testing.T) {
	var data string
	for _, m := range kubernetesManifests(t) {
		if m.Kind == "ConfigMap" && m.Metadata.Name == "pneumatube-config" {
			data = m.Data["pneumatube.yaml"]
		}
	}
	if data == "" {
		t.Fatal("no pneumatube.yaml in the ConfigMap")
	}

	cfg, err := config.Load(writeTemp(t, t.TempDir(), "pneumatube.yaml", data), nil)

	if err != nil {
		t.Fatalf("the ConfigMap's configuration does not load: %v", err)
	}
	if got := cfg.Observability; got.MetricsListen != "0.0.0.0:9464" || !got.MetricsAllowRemote {
		t.Errorf("observability = %+v, want metrics_listen 0.0.0.0:9464 with metrics_allow_remote", got)
	}
}

func TestKubernetesDispatcherNetworkPolicyAdmitsTheMcpAndMetricsPorts(t *testing.T) {
	var dispatcher *manifest
	for _, m := range kubernetesManifests(t) {
		if m.Kind == "NetworkPolicy" && m.Metadata.Name == "dispatcher" {
			dispatcher = &m
		}
	}
	if dispatcher == nil {
		t.Fatal("no NetworkPolicy named dispatcher")
	}

	var admitted []string
	for _, rule := range dispatcher.Spec.Ingress {
		for _, port := range rule.Ports {
			admitted = append(admitted, port.Port.Value)
			if port.Port.Value == "9464" && (len(rule.From) != 1 || rule.From[0].NamespaceSelector == nil ||
				rule.From[0].NamespaceSelector.MatchLabels["pneumatube.io/monitoring"] != "true") {
				t.Errorf("port 9464 sources = %+v, want only the labeled monitoring namespace", rule.From)
			}
		}
	}

	if !slices.Equal(admitted, []string{"8787", "9464"}) {
		t.Errorf("dispatcher ingress ports = %v, want 8787 and 9464", admitted)
	}
}

func TestKubernetesRunnersHaveNoEgressAndAcceptOnlyTheDispatcher(t *testing.T) {
	var runners *manifest
	for _, m := range kubernetesManifests(t) {
		if m.Kind == "NetworkPolicy" && m.Metadata.Name == "runners" {
			runners = &m
		}
	}
	if runners == nil {
		t.Fatal("no NetworkPolicy named runners")
	}

	spec := runners.Spec

	if !slices.Contains(spec.PolicyTypes, "Egress") || len(spec.Egress) != 0 {
		t.Errorf("policy types %v with %d egress rules, want Egress listed and no rule", spec.PolicyTypes, len(spec.Egress))
	}
	if len(spec.Ingress) != 1 || len(spec.Ingress[0].From) != 1 || len(spec.Ingress[0].Ports) != 1 {
		t.Fatalf("ingress = %+v, want one rule with one source and one port", spec.Ingress)
	}
	source := spec.Ingress[0].From[0].PodSelector
	if source == nil || source.MatchLabels["app.kubernetes.io/component"] != "dispatcher" {
		t.Errorf("ingress source = %+v, want the dispatcher", source)
	}
	if got := spec.Ingress[0].Ports[0].Port.Value; got != "7600" {
		t.Errorf("ingress port = %s, want 7600", got)
	}
}

func TestKubernetesKustomizationLeavesSecretsOut(t *testing.T) {
	for _, m := range kubernetesManifests(t) {
		if m.Kind == "Secret" {
			t.Errorf("Secret %s is in the kustomization; applying workloads must leave it alone", m.Metadata.Name)
		}
	}
}

func TestKubernetesSecretExampleHoldsNoValue(t *testing.T) {
	var m manifest
	example := readFile(t, "../../deploy/kubernetes/secret.yaml.example")
	if err := yaml.Unmarshal([]byte(example), &m); err != nil {
		t.Fatal(err)
	}
	if m.Kind != "Secret" || m.Metadata.Name != "pneumatube-server-token" {
		t.Fatal("example must define the pneumatube-server-token Secret")
	}
	want := map[string]string{"token": "", "runner-secret": ""}
	if len(m.Data) != 0 || !maps.Equal(m.StringData, want) {
		t.Fatal("Secret example must define empty token and runner-secret values")
	}
}

// composeFile is the part of the compose example the tests look at.
type composeFile struct {
	Services map[string]struct {
		ReadOnly    bool     `yaml:"read_only"`
		CapDrop     []string `yaml:"cap_drop"`
		SecurityOpt []string `yaml:"security_opt"`
		Networks    []string `yaml:"networks"`
		Ports       []string `yaml:"ports"`
	} `yaml:"services"`
	Networks map[string]struct {
		Internal bool `yaml:"internal"`
	} `yaml:"networks"`
}

func readCompose(t *testing.T) composeFile {
	t.Helper()
	var c composeFile
	if err := yaml.Unmarshal([]byte(readFile(t, "../../deploy/compose/docker-compose.yml")), &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestComposeOnlyTheDispatcherJoinsTheNetworkWithARouteOut(t *testing.T) {
	c := readCompose(t)

	var routed []string
	for name, network := range c.Networks {
		if !network.Internal {
			for service, s := range c.Services {
				if slices.Contains(s.Networks, name) {
					routed = append(routed, service)
				}
			}
		}
	}

	if !slices.Equal(routed, []string{"dispatcher"}) {
		t.Errorf("services on a network with a route out = %v, want only the dispatcher", routed)
	}
	for _, runner := range []string{"runner", "runner-python"} {
		if got := c.Services[runner].Networks; !slices.Equal(got, []string{"runner-net"}) {
			t.Errorf("%s networks = %v, want only runner-net", runner, got)
		}
	}
}

func TestComposePublishesOnlyOnLoopbackAndEveryServiceIsHardened(t *testing.T) {
	c := readCompose(t)

	for name, s := range c.Services {
		if !s.ReadOnly || !slices.Equal(s.CapDrop, []string{"ALL"}) || !slices.Contains(s.SecurityOpt, "no-new-privileges:true") {
			t.Errorf("%s: read_only=%v cap_drop=%v security_opt=%v, want read-only, all capabilities dropped and no-new-privileges", name, s.ReadOnly, s.CapDrop, s.SecurityOpt)
		}
		for _, port := range s.Ports {
			if !strings.HasPrefix(port, "127.0.0.1:") {
				t.Errorf("%s publishes %q, want a port bound to 127.0.0.1", name, port)
			}
		}
	}
	if got := c.Services["dispatcher"].Ports; len(got) != 1 {
		t.Errorf("dispatcher ports = %v, want one published port", got)
	}
}

func TestDeploymentExamplesHoldNoCredentialValue(t *testing.T) {
	for _, dir := range []string{"../../deploy/compose", "../../deploy/kubernetes"} {
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if f.Name() == ".env" {
				continue // The quick start creates this private file and Git ignores it.
			}
			text := strings.ToLower(readFile(t, filepath.Join(dir, f.Name())))
			for _, marker := range []string{"password:", "secret_key", "begin private key", "bearer ey"} {
				if strings.Contains(text, marker) {
					t.Errorf("%s/%s contains %q, want placeholders only", dir, f.Name(), marker)
				}
			}
		}
	}
}
