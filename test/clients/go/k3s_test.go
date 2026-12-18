package clients

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/modules/k3s"
	"go.yaml.in/yaml/v3"
)

const (
	k3sImage = "rancher/k3s:v1.37.4-k3s1"
	// k3sPause is the pause image k3s's kubelet starts each pod with,
	// which the test loads from runwhp's store as it loads alpine.
	k3sPause = "rancher/mirrored-pause:3.10.2"
)

// TestK3s runs testcontainers-go's k3s module: its API server answers this
// machine through the kubeconfig GetKubeConfig gives, with its node Ready,
// and an image LoadImages puts in from runwhp's store runs as a pod.
func TestK3s(t *testing.T) {
	ctx := need(t)
	if os.Getenv("RUNWHP_E2E_K3S") != "1" {
		t.Skip("run by test/e2e with RUNWHP_E2E_K3S=1, on runwhp's own kernel")
	}
	start := time.Now()
	// k3s's packaged components each pull an image from Docker Hub as the
	// server starts; the test needs none of them.
	ctr, err := k3s.Run(ctx, k3sImage, testcontainers.WithCmd("server",
		"--disable=traefik,coredns,metrics-server,local-storage", "--disable-helm-controller", "--tls-san=localhost"))
	testcontainers.CleanupContainer(t, ctr)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("runwhp-timing: k3s start %.1f ms", float64(time.Since(start).Microseconds())/1000)
	kubeconfig, err := ctr.GetKubeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waitNodeReady(ctx, t, kubeconfig)

	if err := ctr.LoadImages(ctx, alpine, k3sPause); err != nil {
		t.Fatal(err)
	}
	kubectl := func(args ...string) string {
		t.Helper()
		code, r, err := ctr.Exec(ctx, append([]string{"kubectl"}, args...), tcexec.Multiplexed())
		if err != nil {
			t.Fatalf("kubectl %s: %v", strings.Join(args, " "), err)
		}
		out, _ := io.ReadAll(r)
		if code != 0 {
			t.Fatalf("kubectl %s: exit %d: %s", strings.Join(args, " "), code, out)
		}
		return string(out)
	}
	kubectl("run", "hello", "--image="+alpine, "--image-pull-policy=Never", "--restart=Never", "--", "sh", "-c", "echo hello from k3s")
	for phase := ""; phase != "Succeeded"; time.Sleep(500 * time.Millisecond) {
		if phase = kubectl("get", "pod", "hello", "-o", "jsonpath={.status.phase}"); phase == "Failed" || ctx.Err() != nil {
			t.Fatalf("the pod is %q: %s", phase, kubectl("describe", "pod", "hello"))
		}
	}
	if out := kubectl("logs", "hello"); out != "hello from k3s\n" {
		t.Errorf("the pod's log: %q", out)
	}
}

// waitNodeReady waits until the API server kubeconfig names lists a node,
// all of them Ready, asking it as kubectl would from this machine.
func waitNodeReady(ctx context.Context, t *testing.T, kubeconfig []byte) {
	t.Helper()
	var kc struct {
		Clusters []struct {
			Cluster struct {
				Server string `yaml:"server"`
				CA     string `yaml:"certificate-authority-data"`
			} `yaml:"cluster"`
		} `yaml:"clusters"`
		Users []struct {
			User struct {
				Cert string `yaml:"client-certificate-data"`
				Key  string `yaml:"client-key-data"`
			} `yaml:"user"`
		} `yaml:"users"`
	}
	if err := yaml.Unmarshal(kubeconfig, &kc); err != nil || len(kc.Clusters) != 1 || len(kc.Users) != 1 {
		t.Fatalf("the kubeconfig: %v\n%s", err, kubeconfig)
	}
	decode := func(s string) []byte {
		b, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			t.Fatalf("the kubeconfig: %v", err)
		}
		return b
	}
	cert, err := tls.X509KeyPair(decode(kc.Users[0].User.Cert), decode(kc.Users[0].User.Key))
	if err != nil {
		t.Fatal(err)
	}
	cas := x509.NewCertPool()
	cas.AppendCertsFromPEM(decode(kc.Clusters[0].Cluster.CA))
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{Certificates: []tls.Certificate{cert}, RootCAs: cas}}}
	url := kc.Clusters[0].Cluster.Server + "/api/v1/nodes"
	var last string
	for ctx.Err() == nil {
		last = nodesReady(client, url)
		if last == "" {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("GET %s: %s", url, last)
}

// nodesReady asks url for the nodes, and says why they are not all Ready,
// or "" if they are.
func nodesReady(client *http.Client, url string) string {
	resp, err := client.Get(url)
	if err != nil {
		return err.Error()
	}
	defer resp.Body.Close()
	var nodes struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				Conditions []struct {
					Type, Status string
				} `json:"conditions"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&nodes); err != nil || resp.StatusCode != http.StatusOK {
		return fmt.Sprintf("%s: %v", resp.Status, err)
	}
	if len(nodes.Items) == 0 {
		return "no nodes"
	}
	for _, n := range nodes.Items {
		ready := false
		for _, c := range n.Status.Conditions {
			ready = ready || c.Type == "Ready" && c.Status == "True"
		}
		if !ready {
			return n.Metadata.Name + " is not Ready"
		}
	}
	return ""
}
