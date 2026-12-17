package runwhp.clients;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import com.github.dockerjava.api.command.CreateContainerCmd;
import com.github.dockerjava.api.command.InspectContainerResponse;
import com.github.dockerjava.api.model.ExposedPort;
import com.github.dockerjava.api.model.HealthCheck;
import com.github.dockerjava.api.model.PortBinding;
import com.github.dockerjava.api.model.Ports;
import com.sun.net.httpserver.HttpServer;
import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.net.InetSocketAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.net.URI;
import java.net.http.HttpClient;
import java.net.http.HttpRequest;
import java.net.http.HttpResponse;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.time.Duration;
import java.util.Arrays;
import java.util.List;
import java.util.Map;
import java.util.concurrent.CopyOnWriteArrayList;
import java.util.function.Consumer;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.MethodOrderer;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.TestMethodOrder;
import org.junit.jupiter.api.io.TempDir;
import org.testcontainers.Testcontainers;
import org.testcontainers.containers.BindMode;
import org.testcontainers.containers.Container.ExecResult;
import org.testcontainers.containers.GenericContainer;
import org.testcontainers.containers.Network;
import org.testcontainers.containers.wait.strategy.Wait;
import org.testcontainers.images.builder.ImageFromDockerfile;
import org.testcontainers.images.builder.Transferable;
import org.testcontainers.utility.MountableFile;

/** Testcontainers' GenericContainer, as most tests use it. */
@TestMethodOrder(MethodOrderer.MethodName.class)
class CoreTest {
    @BeforeAll
    static void ready() {
        Images.ready();
    }

    private static final HttpClient HTTP = HttpClient.newBuilder().connectTimeout(Duration.ofSeconds(10)).build();

    private static String get(String url) throws Exception {
        HttpResponse<String> r = HTTP.send(HttpRequest.newBuilder(URI.create(url)).timeout(Duration.ofSeconds(10)).build(),
                HttpResponse.BodyHandlers.ofString());
        assertEquals(200, r.statusCode(), url);
        return r.body();
    }

    // --init, as HostConfig.Init: a sleep that is PID 1 takes no SIGTERM, and
    // Testcontainers stops a container with a timeout.
    private static final Consumer<CreateContainerCmd> INIT = cmd -> cmd.getHostConfig().withInit(true);

    private static GenericContainer<?> sleeper() {
        return new GenericContainer<>(Images.ALPINE).withCommand("sleep", "300").withCreateContainerCmdModifier(INIT);
    }

    private static String exec(GenericContainer<?> c, String... cmd) throws Exception {
        ExecResult r = c.execInContainer(cmd);
        assertEquals(0, r.getExitCode(), String.join(" ", cmd) + ": " + r.getStderr());
        return r.getStdout().trim();
    }

    @Test
    void httpWaitPortsEnvAndLabels() throws Exception {
        try (GenericContainer<?> web = new GenericContainer<>(Images.NGINX)
                .withExposedPorts(80)
                .withEnv("RUNWHP_TC", "java")
                .withLabel("runwhp.test", "core")
                .waitingFor(Wait.forHttp("/").forStatusCode(200).forResponsePredicate(b -> b.contains("nginx")))) {
            long t0 = System.nanoTime();
            web.start();
            Images.timing("java nginx start", t0);
            assertTrue(get("http://" + web.getHost() + ":" + web.getMappedPort(80) + "/").contains("Welcome to nginx"));
            InspectContainerResponse info = web.getContainerInfo();
            assertEquals("core", info.getConfig().getLabels().get("runwhp.test"));
            assertTrue(Arrays.asList(info.getConfig().getEnv()).contains("RUNWHP_TC=java"));
            assertEquals("java", exec(web, "printenv", "RUNWHP_TC"));
        }
    }

    @Test
    void genericContainerStart() throws Exception {
        // The bench's start: a container with a port, ready once it listens.
        try (GenericContainer<?> redis = new GenericContainer<>(Images.REDIS).withExposedPorts(6379)) {
            long t0 = System.nanoTime();
            redis.start();
            Images.timing("java redis start", t0);
            assertTrue(redis.isRunning());
        }
    }

    @Test
    void fixedHostPortAndListeningWait() throws Exception {
        int port;
        try (ServerSocket s = new ServerSocket(0)) {
            port = s.getLocalPort();
        }
        final int hostPort = port;
        try (GenericContainer<?> nc = new GenericContainer<>(Images.ALPINE)
                .withCommand("sh", "-c", "echo hello-fixed > /tmp/hi; exec nc -lk -p 8080 -e cat /tmp/hi")
                .withCreateContainerCmdModifier(INIT)
                .withExposedPorts(8080)
                .withCreateContainerCmdModifier(cmd -> cmd.getHostConfig().withPortBindings(
                        new PortBinding(Ports.Binding.bindPort(hostPort), new ExposedPort(8080))))
                .waitingFor(Wait.forListeningPort())) {
            nc.start();
            assertEquals(hostPort, nc.getMappedPort(8080));
            try (Socket s = new Socket(nc.getHost(), hostPort);
                 BufferedReader r = new BufferedReader(new InputStreamReader(s.getInputStream(), StandardCharsets.UTF_8))) {
                assertEquals("hello-fixed", r.readLine());
            }
        }
    }

    @Test
    void logWaitEntrypointAndConsumer() throws Exception {
        List<String> lines = new CopyOnWriteArrayList<>();
        try (GenericContainer<?> c = new GenericContainer<>(Images.ALPINE)
                .withCreateContainerCmdModifier(cmd -> cmd.withEntrypoint("/bin/sh", "-c"))
                // One argument for sh -c: withCommand(String) would split it at spaces.
                .withCommand(new String[] {"echo starting; sleep 1; echo ready-now; echo err-line >&2; sleep 300"})
                .withCreateContainerCmdModifier(INIT)
                .withLogConsumer(f -> lines.add(f.getUtf8String().trim()))
                .waitingFor(Wait.forLogMessage(".*ready-now.*", 1))) {
            c.start();
            assertTrue(c.getLogs().contains("starting"), c.getLogs());
            long deadline = System.currentTimeMillis() + 5000;
            while (!lines.contains("err-line") && System.currentTimeMillis() < deadline) {
                Thread.sleep(50);
            }
            assertTrue(lines.containsAll(List.of("starting", "ready-now", "err-line")), lines.toString());
            assertEquals(List.of("/bin/sh", "-c"), Arrays.asList(c.getContainerInfo().getConfig().getEntrypoint()));
        }
    }

    @Test
    void healthcheckWait() throws Exception {
        try (GenericContainer<?> c = new GenericContainer<>(Images.ALPINE)
                .withCommand("sh", "-c", "sleep 1; touch /tmp/ok; sleep 300")
                .withCreateContainerCmdModifier(INIT)
                .withCreateContainerCmdModifier(cmd -> cmd.withHealthcheck(new HealthCheck()
                        .withTest(List.of("CMD-SHELL", "test -f /tmp/ok"))
                        .withInterval(Duration.ofMillis(200).toNanos())
                        .withRetries(50)))
                .waitingFor(Wait.forHealthcheck())) {
            c.start();
            assertEquals("healthy", c.getCurrentContainerInfo().getState().getHealth().getStatus());
        }
    }

    @Test
    void execAndCopying(@TempDir Path dir) throws Exception {
        Path in = dir.resolve("after.txt");
        Files.writeString(in, "copied after start\n");
        try (GenericContainer<?> c = sleeper().withCopyToContainer(Transferable.of("before start"), "/data/before.txt")) {
            c.start();
            assertEquals("before start", exec(c, "cat", "/data/before.txt"));

            ExecResult failed = c.execInContainer("sh", "-c", "echo oops >&2; exit 3");
            assertEquals(3, failed.getExitCode());
            assertEquals("oops", failed.getStderr().trim());

            c.copyFileToContainer(MountableFile.forHostPath(in), "/data/after.txt");
            assertEquals("copied after start", exec(c, "cat", "/data/after.txt"));

            exec(c, "sh", "-c", "seq 1 5000 > /data/out.txt");
            Path out = dir.resolve("out.txt");
            c.copyFileFromContainer("/data/out.txt", out.toString());
            List<String> got = Files.readAllLines(out);
            assertEquals(5000, got.size());
            assertEquals("5000", got.get(4999));
        }
    }

    @Test
    void bindMountAndTmpfs(@TempDir Path dir) throws Exception {
        Files.writeString(dir.resolve("in.txt"), "from the host\n");
        try (GenericContainer<?> c = sleeper()
                .withFileSystemBind(dir.toString(), "/mnt", BindMode.READ_WRITE)
                .withTmpFs(Map.of("/scratch", "rw,size=16m"))) {
            c.start();
            assertEquals("from the host", exec(c, "cat", "/mnt/in.txt"));
            exec(c, "sh", "-c", "echo from the container > /mnt/out.txt");
            assertEquals("from the container\n", Files.readString(dir.resolve("out.txt")));
            String mounts = exec(c, "cat", "/proc/mounts");
            assertTrue(mounts.lines().anyMatch(l -> l.startsWith("tmpfs /scratch ")), mounts);
        }
    }

    @Test
    void networkWithAliases() throws Exception {
        try (Network net = Network.newNetwork();
             GenericContainer<?> web = new GenericContainer<>(Images.NGINX)
                     .withNetwork(net).withNetworkAliases("web", "www")
                     .withExposedPorts(80).waitingFor(Wait.forHttp("/"));
             GenericContainer<?> client = sleeper().withNetwork(net)) {
            web.start();
            client.start();
            assertTrue(exec(client, "wget", "-qO-", "http://web/").contains("Welcome to nginx"));
            assertTrue(exec(client, "wget", "-qO-", "http://www/").contains("Welcome to nginx"));
        }
    }

    @Test
    void imageFromDockerfile() throws Exception {
        ImageFromDockerfile image = new ImageFromDockerfile()
                .withFileFromString("Dockerfile", String.join("\n",
                        "FROM " + Images.ALPINE.asCanonicalNameString(),
                        "COPY hello.txt /hello.txt",
                        "RUN echo built > /built.txt",
                        "CMD [\"sleep\", \"300\"]", ""))
                .withFileFromString("hello.txt", "hello from the context\n");
        try (GenericContainer<?> c = new GenericContainer<>(image).withCreateContainerCmdModifier(INIT)) {
            c.start();
            assertEquals("hello from the context", exec(c, "cat", "/hello.txt"));
            assertEquals("built", exec(c, "cat", "/built.txt"));
        }
    }

    @Test
    void exposeHostPorts() throws Exception {
        HttpServer server = HttpServer.create(new InetSocketAddress("127.0.0.1", 0), 0);
        server.createContext("/", x -> {
            byte[] body = "from the host".getBytes(StandardCharsets.UTF_8);
            x.sendResponseHeaders(200, body.length);
            x.getResponseBody().write(body);
            x.close();
        });
        server.start();
        try {
            int port = server.getAddress().getPort();
            Testcontainers.exposeHostPorts(port);
            try (GenericContainer<?> c = sleeper().withAccessToHost(true)) {
                c.start();
                assertEquals("from the host", exec(c, "wget", "-qO-", "http://host.testcontainers.internal:" + port + "/"));
            }
        } finally {
            server.stop(0);
        }
    }

    @Test
    void createModifierMemory() throws Exception {
        long mem = 256L << 20;
        try (GenericContainer<?> c = sleeper().withCreateContainerCmdModifier(cmd -> cmd.getHostConfig().withMemory(mem))) {
            c.start();
            assertEquals(mem, c.getContainerInfo().getHostConfig().getMemory());
            // The limit the container sees: its cgroup's, as Docker sets it,
            // or, where the guest has no more memory than that, as on
            // runwhp, all the guest has.
            long limit = Long.parseLong(exec(c, "sh", "-c",
                    "cat /sys/fs/cgroup/memory.max 2>/dev/null || awk '/MemTotal/ {print $2 * 1024}' /proc/meminfo"));
            assertTrue(limit <= mem, "memory limit " + limit);
        }
    }
}
