package runwhp.clients;

import org.testcontainers.DockerClientFactory;
import org.testcontainers.utility.DockerImageName;

/**
 * The images the suite runs. The e2e test pulls each into the API's store
 * from its mirror first, so that Testcontainers finds them there and pulls
 * none from Docker Hub; Ryuk's and sshd's, which Testcontainers names
 * itself, are in its list too.
 */
final class Images {
    static final DockerImageName ALPINE = DockerImageName.parse("alpine:3.20");
    static final DockerImageName NGINX = DockerImageName.parse("nginx:alpine");
    static final DockerImageName REDIS = DockerImageName.parse("redis:7-alpine");
    static final DockerImageName POSTGRES = DockerImageName.parse("postgres:17-alpine");
    static final DockerImageName MYSQL = DockerImageName.parse("mysql:8.4");
    static final DockerImageName KAFKA = DockerImageName.parse("apache/kafka-native:4.4.0");
    static final DockerImageName K3S = DockerImageName.parse("rancher/k3s:v1.37.4-k3s1");

    private Images() {}

    /**
     * Connects, runs Testcontainers' start-up checks and starts Ryuk, which
     * the first container a class starts would otherwise pay for in its
     * timing.
     */
    static void ready() {
        DockerClientFactory.instance().client();
    }

    /** Prints a container's log if it took over a minute to start: its times tell where they went. */
    static void slow(org.testcontainers.containers.GenericContainer<?> c, long startNanos) {
        if (System.nanoTime() - startNanos > 60_000_000_000L) {
            c.getLogs().lines().forEach(l -> System.out.println("runwhp-slow: " + l));
        }
    }

    /** Prints how long a step took, for out/bench to collect. */
    static void timing(String what, long startNanos) {
        System.out.printf("runwhp-timing: %s %.1f ms%n", what, (System.nanoTime() - startNanos) / 1e6);
    }
}
