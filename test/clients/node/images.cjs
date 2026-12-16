"use strict";
// The images the suite runs. The e2e test pulls each into the API's store
// from its mirror first, so that Testcontainers finds them there and pulls
// none from Docker Hub; Ryuk's and sshd's, which Testcontainers names
// itself, are in its list too.
module.exports = {
  ALPINE: "alpine:3.20",
  NGINX: "nginx:alpine",
  REDIS: "redis:7-alpine",
  POSTGRES: "postgres:17-alpine",
  MYSQL: "mysql:8.4",
  // The Kafka module runs Confluent's images, cp-kafka's start script and all.
  KAFKA: "confluentinc/cp-kafka:8.4.1",

  // ready connects, runs Testcontainers' checks and starts Ryuk, which the
  // first container a file starts would otherwise pay for in its timing.
  async ready() {
    const { getContainerRuntimeClient, getReaper } = require("testcontainers");
    await getReaper(await getContainerRuntimeClient());
  },

  // timing prints how long a step took, for out/bench to collect.
  timing(what, t0) {
    console.log(`runwhp-timing: ${what} ${(performance.now() - t0).toFixed(1)} ms`);
  },
};
