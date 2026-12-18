package runwhp.clients;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.fail;

import io.fabric8.kubernetes.api.model.ConfigMap;
import io.fabric8.kubernetes.api.model.ConfigMapBuilder;
import io.fabric8.kubernetes.api.model.Node;
import io.fabric8.kubernetes.client.Config;
import io.fabric8.kubernetes.client.KubernetesClient;
import io.fabric8.kubernetes.client.KubernetesClientBuilder;
import java.util.List;
import java.util.Map;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.condition.EnabledIfEnvironmentVariable;
import org.testcontainers.k3s.K3sContainer;

/**
 * Testcontainers' k3s module: a Kubernetes API server, through fabric8's
 * client. The e2e test runs it on runwhp's own kernel, with
 * RUNWHP_E2E_K3S=1.
 */
@EnabledIfEnvironmentVariable(named = "RUNWHP_E2E_K3S", matches = "1")
class K3sTest {
    @BeforeAll
    static void ready() {
        Images.ready();
    }

    @Test
    void k3s() throws Exception {
        try (K3sContainer k3s = new K3sContainer(Images.K3S)) {
            // k3s's packaged components each pull an image from Docker Hub as
            // the server starts; the test needs none of them.
            k3s.withCommand("server", "--disable=traefik,coredns,metrics-server,local-storage",
                    "--disable-helm-controller", "--tls-san=" + k3s.getHost());
            long t0 = System.nanoTime();
            k3s.start();
            Images.timing("k3s start", t0);
            Config config = Config.fromKubeconfig(k3s.getKubeConfigYaml());
            try (KubernetesClient client = new KubernetesClientBuilder().withConfig(config).build()) {
                long deadline = System.nanoTime() + 120_000_000_000L;
                while (!ready(client.nodes().list().getItems())) {
                    if (System.nanoTime() > deadline) {
                        fail("no Ready node in 120 s: " + client.nodes().list().getItems());
                    }
                    Thread.sleep(500);
                }
                ConfigMap cm = new ConfigMapBuilder()
                        .withNewMetadata().withName("runwhp").endMetadata()
                        .withData(Map.of("greeting", "hello from k3s"))
                        .build();
                client.configMaps().inNamespace("default").resource(cm).create();
                assertEquals("hello from k3s",
                        client.configMaps().inNamespace("default").withName("runwhp").get().getData().get("greeting"));
                client.configMaps().inNamespace("default").withName("runwhp").delete();
            }
        }
    }

    /** Whether there are nodes and all are Ready. */
    private static boolean ready(List<Node> nodes) {
        return !nodes.isEmpty() && nodes.stream().allMatch(n -> n.getStatus().getConditions().stream()
                .anyMatch(c -> c.getType().equals("Ready") && c.getStatus().equals("True")));
    }
}
