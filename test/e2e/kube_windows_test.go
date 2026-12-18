//go:build windows

package e2e

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// kindCluster is a kind cluster on a test's Engine API, through the docker
// CLI, as kind runs it, with a kubeconfig of its own.
type kindCluster struct {
	d                         *dockerAPI
	kind, kubectl, kubeconfig string
	name                      string
}

// newKind gives kind and kubectl for a cluster named name on d, or skips
// unless RUNWHP_E2E_KIND and RUNWHP_E2E_KUBECTL name them.
func newKind(t *testing.T, d *dockerAPI, name string) *kindCluster {
	t.Helper()
	kind, kubectl := os.Getenv("RUNWHP_E2E_KIND"), os.Getenv("RUNWHP_E2E_KUBECTL")
	if kind == "" || kubectl == "" {
		t.Skip("set RUNWHP_E2E_KIND and RUNWHP_E2E_KUBECTL to kind.exe and kubectl.exe to run kind's tests")
	}
	return &kindCluster{d: d, kind: kind, kubectl: kubectl, name: name,
		kubeconfig: filepath.Join(t.TempDir(), "kubeconfig")}
}

// env is the test API's client environment, with the docker CLI on PATH,
// where kind looks for it, and the cluster's kubeconfig and kubectl's
// cache beside it, not in the user's ~/.kube.
func (k *kindCluster) env() []string {
	return append(k.d.env(), "PATH="+filepath.Dir(k.d.docker)+string(os.PathListSeparator)+os.Getenv("PATH"),
		"KUBECONFIG="+k.kubeconfig, "KUBECACHEDIR="+filepath.Join(filepath.Dir(k.kubeconfig), "cache"))
}

func (k *kindCluster) command(tool string, args ...string) *exec.Cmd {
	cmd := exec.Command(tool, args...)
	cmd.Env = k.env()
	return cmd
}

func (k *kindCluster) run(stdin io.Reader, tool string, args ...string) result {
	k.d.t.Helper()
	cmd := k.command(tool, args...)
	cmd.Stdin = stdin
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := runGuarded(k.d.t, cmd)
	return result{stdout.String(), stderr.String(), exitCode(err)}
}

// ok runs kind with args and fails the test unless it succeeds.
func (k *kindCluster) ok(args ...string) string {
	k.d.t.Helper()
	r := k.run(nil, k.kind, args...)
	if r.code != 0 {
		k.d.t.Fatalf("kind %s: %+v", strings.Join(args, " "), r)
	}
	return r.stdout
}

// kube runs kubectl with args, and stdin if not empty, and fails the test
// unless it succeeds.
func (k *kindCluster) kube(stdin string, args ...string) string {
	k.d.t.Helper()
	var in io.Reader
	if stdin != "" {
		in = strings.NewReader(stdin)
	}
	r := k.run(in, k.kubectl, args...)
	if r.code != 0 {
		k.d.t.Fatalf("kubectl %s: %+v", strings.Join(args, " "), r)
	}
	return r.stdout
}

// whoamiHost is the pod's name traefik/whoami answers with.
var whoamiHost = regexp.MustCompile(`Hostname: (whoami-\S+)`)

// TestKind runs a kind cluster, a control plane and a worker, through the
// docker CLI on runwhp's API, and what kind's users do with one: nodes
// Ready with CoreDNS answering, images loaded from runwhp's store and run
// with imagePullPolicy Never, a NodePort reached from this machine through
// extraPortMappings, kubectl port-forward, pod to pod and a ClusterIP
// Service across the nodes, a NetworkPolicy, kindnetd's, enforced, and a
// delete that leaves no container or volume.
func TestKind(t *testing.T) {
	if otherKernel() {
		t.Skip("WSL's kernel has kube-proxy's and kindnetd's netfilter pieces as modules, which this configuration does not load")
	}
	// The memory after the place among the parallel tests: a test holding
	// memory while it waits for a place, which tests waiting for memory
	// hold, would wait for ever (m53-5).
	parallel(t)
	bigMemory(t, 5)
	d := newDockerAPI(t)
	k := newKind(t, d, "e2e")
	node, whoami, client := d.image(kindNode), d.image("traefik/whoami:v1.12.0"), d.image(busybox)

	port := freePort(t)
	config := filepath.Join(t.TempDir(), "kind.yaml")
	if err := os.WriteFile(config, fmt.Appendf(nil, `kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
- role: control-plane
  extraPortMappings:
  - {containerPort: 30080, hostPort: %s, listenAddress: 127.0.0.1}
- role: worker
`, port), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	k.ok("create", "cluster", "--name", k.name, "--image", node, "--config", config, "--kubeconfig", k.kubeconfig)
	deleted := false
	t.Cleanup(func() {
		if !deleted {
			k.run(nil, k.kind, "delete", "cluster", "--name", k.name, "--kubeconfig", k.kubeconfig)
		}
	})
	k.kube("", "wait", "--for=condition=Ready", "nodes", "--all", "--timeout=180s")
	k.kube("", "-n", "kube-system", "rollout", "status", "deployment/coredns", "--timeout=180s")
	t.Logf("cluster Ready in %.1f s", time.Since(start).Seconds())

	k.ok("load", "docker-image", "--name", k.name, whoami, client)
	k.kube(fmt.Sprintf(`apiVersion: apps/v1
kind: Deployment
metadata: {name: whoami}
spec:
  replicas: 1
  selector: {matchLabels: {app: whoami}}
  template:
    metadata: {labels: {app: whoami}}
    spec:
      nodeSelector: {kubernetes.io/hostname: %[1]s-worker}
      containers:
      - {name: whoami, image: %[2]s, imagePullPolicy: Never, ports: [{containerPort: 80}]}
---
apiVersion: v1
kind: Service
metadata: {name: whoami}
spec:
  type: NodePort
  selector: {app: whoami}
  ports: [{port: 80, targetPort: 80, nodePort: 30080}]
---
apiVersion: v1
kind: Pod
metadata: {name: client}
spec:
  nodeSelector: {kubernetes.io/hostname: %[1]s-control-plane}
  tolerations: [{key: node-role.kubernetes.io/control-plane, operator: Exists, effect: NoSchedule}]
  containers:
  - {name: client, image: %[3]s, imagePullPolicy: Never, command: [sleep, "3600"]}
`, k.name, whoami, client), "apply", "-f", "-")
	k.kube("", "rollout", "status", "deployment/whoami", "--timeout=120s")
	k.kube("", "wait", "--for=condition=Ready", "pod/client", "--timeout=120s")

	// From the control plane's pod to the worker's, by address and by the
	// Service's name, through CoreDNS and kube-proxy.
	podIP := strings.TrimSpace(k.kube("", "get", "pods", "-l", "app=whoami", "-o", "jsonpath={.items[0].status.podIP}"))
	for _, url := range []string{"http://" + podIP + "/", "http://whoami.default.svc.cluster.local/"} {
		if out := k.kube("", "exec", "client", "--", "wget", "-qO-", "-T", "10", url); !whoamiHost.MatchString(out) {
			t.Errorf("wget %s from the control plane's pod: %q", url, out)
		}
	}

	// The NodePort from this machine, through extraPortMappings.
	get := func(url string) string {
		t.Helper()
		var last error
		for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
			resp, err := (&http.Client{Timeout: 5 * time.Second}).Get(url)
			if err != nil {
				last = err
				continue
			}
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return string(body)
		}
		t.Fatalf("GET %s: %v", url, last)
		return ""
	}
	if out := get("http://127.0.0.1:" + port + "/");  !whoamiHost.MatchString(out) {
		t.Errorf("the NodePort through extraPortMappings: %q", out)
	}

	// kubectl port-forward.
	local := freePort(t)
	pf := k.command(k.kubectl, "port-forward", "service/whoami", local+":80")
	out, err := pf.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := pf.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pf.Process.Kill(); pf.Wait() })
	if line, _ := bufio.NewReader(out).ReadString('\n'); !strings.HasPrefix(line, "Forwarding from") {
		t.Fatalf("kubectl port-forward: %q", line)
	}
	go io.Copy(io.Discard, out)
	if body := get("http://127.0.0.1:" + local + "/"); !whoamiHost.MatchString(body) {
		t.Errorf("through kubectl port-forward: %q", body)
	}

	// kindnetd enforces a NetworkPolicy that lets nothing in.
	k.kube(`apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: deny}
spec:
  podSelector: {matchLabels: {app: whoami}}
  policyTypes: [Ingress]
`, "apply", "-f", "-")
	for deadline := time.Now().Add(30 * time.Second); ; {
		r := k.run(nil, k.kubectl, "exec", "client", "--", "wget", "-qO-", "-T", "3", "http://"+podIP+"/")
		if r.code != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("still reached the pod 30 s past a NetworkPolicy that lets nothing in: %+v", r)
			break
		}
	}

	k.ok("delete", "cluster", "--name", k.name, "--kubeconfig", k.kubeconfig)
	deleted = true
	if ids := d.dok("ps", "-aq"); ids != "" {
		t.Errorf("containers after kind delete: %q", ids)
	}
	if ids := d.dok("volume", "ls", "-q"); ids != "" {
		t.Errorf("volumes after kind delete: %q", ids)
	}
}
