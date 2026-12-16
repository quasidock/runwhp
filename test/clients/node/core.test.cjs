"use strict";
// Testcontainers' GenericContainer, as most tests use it.
const { before, test } = require("node:test");
const assert = require("node:assert/strict");
const fs = require("node:fs");
const http = require("node:http");
const net = require("node:net");
const os = require("node:os");
const path = require("node:path");
const { GenericContainer, Network, TestContainers, Wait } = require("testcontainers");
const images = require("./images.cjs");

before(images.ready);

const T = { timeout: 180_000 };

function sleeper() {
  return new GenericContainer(images.ALPINE).withCommand(["sleep", "300"]);
}

async function exec(c, cmd) {
  const r = await c.exec(cmd);
  assert.equal(r.exitCode, 0, `${cmd.join(" ")}: ${r.stderr}`);
  return r.stdout.trim();
}

function tempDir() {
  return fs.mkdtempSync(path.join(os.tmpdir(), "runwhp-tc-node-"));
}

async function freePort() {
  return new Promise((resolve, reject) => {
    const s = net.createServer();
    s.on("error", reject);
    s.listen(0, "127.0.0.1", () => {
      const { port } = s.address();
      s.close(() => resolve(port));
    });
  });
}

// readStream reads a stream whole.
async function readStream(stream) {
  const chunks = [];
  for await (const chunk of stream) {
    chunks.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk));
  }
  return Buffer.concat(chunks);
}

// firstTarFile is the content of the first regular file in a tar.
function firstTarFile(tar) {
  for (let off = 0; off + 512 <= tar.length; ) {
    const header = tar.subarray(off, off + 512);
    if (header.every((b) => b === 0)) break;
    const size = parseInt(header.subarray(124, 136).toString("ascii").replace(/\0.*$/, "").trim() || "0", 8);
    const type = String.fromCharCode(header[156] || 48);
    off += 512;
    if (type === "0" || type === "\0") return tar.subarray(off, off + size);
    off += Math.ceil(size / 512) * 512;
  }
  throw new Error("no file in the tar");
}

test("http wait, ports, env and labels", T, async () => {
  const t0 = performance.now();
  const web = await new GenericContainer(images.NGINX)
    .withExposedPorts(80)
    .withEnvironment({ RUNWHP_TC: "node" })
    .withLabels({ "runwhp.test": "core" })
    .withWaitStrategy(Wait.forHttp("/", 80).forStatusCode(200).forResponsePredicate((b) => b.includes("nginx")))
    .start();
  images.timing("node nginx start", t0);
  try {
    const res = await fetch(`http://${web.getHost()}:${web.getMappedPort(80)}/`);
    assert.equal(res.status, 200);
    assert.match(await res.text(), /Welcome to nginx/);
    assert.equal(web.getLabels()["runwhp.test"], "core");
    assert.equal(await exec(web, ["printenv", "RUNWHP_TC"]), "node");
  } finally {
    await web.stop();
  }
});

test("generic container start", T, async () => {
  // The bench's start: a container with a port, ready once it listens.
  const t0 = performance.now();
  const redis = await new GenericContainer(images.REDIS).withExposedPorts(6379).start();
  images.timing("node redis start", t0);
  await redis.stop();
});

test("fixed host port and listening wait", T, async () => {
  const port = await freePort();
  const c = await new GenericContainer(images.ALPINE)
    .withCommand(["sh", "-c", "echo hello-fixed > /tmp/hi; exec nc -lk -p 8080 -e cat /tmp/hi"])
    .withExposedPorts({ container: 8080, host: port })
    .withWaitStrategy(Wait.forListeningPorts())
    .start();
  try {
    assert.equal(c.getMappedPort(8080), port);
    const line = await new Promise((resolve, reject) => {
      const s = net.connect(port, c.getHost());
      let data = "";
      s.on("data", (d) => (data += d));
      s.on("end", () => resolve(data.trim()));
      s.on("error", reject);
    });
    assert.equal(line, "hello-fixed");
  } finally {
    await c.stop();
  }
});

test("log wait, entrypoint and consumer", T, async () => {
  const lines = [];
  const c = await new GenericContainer(images.ALPINE)
    .withEntrypoint(["/bin/sh", "-c"])
    .withCommand(["echo starting; sleep 1; echo ready-now; echo err-line >&2; sleep 300"])
    .withLogConsumer((stream) => stream.on("data", (line) => lines.push(String(line).trim())))
    .withWaitStrategy(Wait.forLogMessage("ready-now"))
    .start();
  try {
    const deadline = Date.now() + 5000;
    while (!lines.includes("err-line") && Date.now() < deadline) {
      await new Promise((r) => setTimeout(r, 50));
    }
    for (const want of ["starting", "ready-now", "err-line"]) {
      assert.ok(lines.includes(want), `${want} in ${JSON.stringify(lines)}`);
    }
  } finally {
    await c.stop();
  }
});

test("healthcheck wait", T, async () => {
  const c = await new GenericContainer(images.ALPINE)
    .withCommand(["sh", "-c", "sleep 1; touch /tmp/ok; sleep 300"])
    .withHealthCheck({ test: ["CMD-SHELL", "test -f /tmp/ok"], interval: 200, retries: 50 })
    .withWaitStrategy(Wait.forHealthCheck())
    .start();
  await c.stop();
});

test("exec and copying", T, async () => {
  const dir = tempDir();
  const after = path.join(dir, "after.txt");
  fs.writeFileSync(after, "copied after start\n");
  const c = await sleeper().withCopyContentToContainer([{ content: "before start", target: "/data/before.txt" }]).start();
  try {
    assert.equal(await exec(c, ["cat", "/data/before.txt"]), "before start");

    const failed = await c.exec(["sh", "-c", "echo oops >&2; exit 3"]);
    assert.equal(failed.exitCode, 3);
    assert.equal(failed.stderr.trim(), "oops");

    await c.copyFilesToContainer([{ source: after, target: "/data/after.txt" }]);
    assert.equal(await exec(c, ["cat", "/data/after.txt"]), "copied after start");

    await exec(c, ["sh", "-c", "seq 1 5000 > /data/out.txt"]);
    const out = firstTarFile(await readStream(await c.copyArchiveFromContainer("/data/out.txt"))).toString().trim().split("\n");
    assert.equal(out.length, 5000);
    assert.equal(out[4999], "5000");
  } finally {
    await c.stop();
  }
});

test("bind mount and tmpfs", T, async () => {
  const dir = tempDir();
  fs.writeFileSync(path.join(dir, "in.txt"), "from the host\n");
  const c = await sleeper()
    .withBindMounts([{ source: dir, target: "/mnt", mode: "rw" }])
    .withTmpFs({ "/scratch": "rw,size=16m" })
    .start();
  try {
    assert.equal(await exec(c, ["cat", "/mnt/in.txt"]), "from the host");
    await exec(c, ["sh", "-c", "echo from the container > /mnt/out.txt"]);
    assert.equal(fs.readFileSync(path.join(dir, "out.txt"), "utf8"), "from the container\n");
    const mounts = await exec(c, ["cat", "/proc/mounts"]);
    assert.ok(mounts.split("\n").some((l) => l.startsWith("tmpfs /scratch ")), mounts);
  } finally {
    await c.stop();
  }
});

test("network with aliases", T, async () => {
  const network = await new Network().start();
  try {
    const web = await new GenericContainer(images.NGINX)
      .withNetwork(network)
      .withNetworkAliases("web", "www")
      .withExposedPorts(80)
      .withWaitStrategy(Wait.forHttp("/", 80))
      .start();
    const client = await sleeper().withNetwork(network).start();
    try {
      assert.match(await exec(client, ["wget", "-qO-", "http://web/"]), /Welcome to nginx/);
      assert.match(await exec(client, ["wget", "-qO-", "http://www/"]), /Welcome to nginx/);
    } finally {
      await client.stop();
      await web.stop();
    }
  } finally {
    await network.stop();
  }
});

test("image from a Dockerfile", T, async () => {
  const dir = tempDir();
  fs.writeFileSync(
    path.join(dir, "Dockerfile"),
    [`FROM ${images.ALPINE}`, "COPY hello.txt /hello.txt", "RUN echo built > /built.txt", 'CMD ["sleep", "300"]', ""].join("\n"),
  );
  fs.writeFileSync(path.join(dir, "hello.txt"), "hello from the context\n");
  const image = await GenericContainer.fromDockerfile(dir).build();
  const c = await image.start();
  try {
    assert.equal(await exec(c, ["cat", "/hello.txt"]), "hello from the context");
    assert.equal(await exec(c, ["cat", "/built.txt"]), "built");
  } finally {
    await c.stop();
  }
});

test("expose host ports", T, async () => {
  const server = http.createServer((_, res) => res.end("from the host"));
  await new Promise((r) => server.listen(0, "127.0.0.1", r));
  try {
    const { port } = server.address();
    await TestContainers.exposeHostPorts(port);
    const c = await sleeper().start();
    try {
      assert.equal(await exec(c, ["wget", "-qO-", `http://host.testcontainers.internal:${port}/`]), "from the host");
    } finally {
      await c.stop();
    }
  } finally {
    server.close();
  }
});

test("resources quota", T, async () => {
  const mem = 256 * 1024 * 1024;
  const c = await sleeper().withResourcesQuota({ memory: 0.25 }).start();
  try {
    // The limit the container sees: its cgroup's, as Docker sets it, or,
    // where the guest has no more memory than that, as on runwhp, all the
    // guest has.
    const limit = Number(
      await exec(c, ["sh", "-c", "cat /sys/fs/cgroup/memory.max 2>/dev/null || awk '/MemTotal/ {print $2 * 1024}' /proc/meminfo"]),
    );
    assert.ok(limit <= mem, `memory limit ${limit}`);
  } finally {
    await c.stop();
  }
});
