"use strict";
// Testcontainers' modules: databases, a broker and a cache, through their
// clients.
const { before, test } = require("node:test");
const assert = require("node:assert/strict");
const { randomUUID } = require("node:crypto");
const { PostgreSqlContainer } = require("@testcontainers/postgresql");
const { MySqlContainer } = require("@testcontainers/mysql");
const { KafkaContainer } = require("@testcontainers/kafka");
const { RedisContainer } = require("@testcontainers/redis");
const { Client } = require("pg");
const mysql = require("mysql2/promise");
const { Kafka, logLevel } = require("kafkajs");
const { createClient } = require("redis");
const images = require("./images.cjs");

before(images.ready);

// KafkaJS warns of its default partitioner on every producer.
process.env.KAFKAJS_NO_PARTITIONER_WARNING = "1";

const T = { timeout: 300_000 };

test("postgres", T, async () => {
  const t0 = performance.now();
  const pg = await new PostgreSqlContainer(images.POSTGRES).start();
  images.timing("node postgres start", t0);
  try {
    const client = new Client({ connectionString: pg.getConnectionUri() });
    await client.connect();
    try {
      const v = await client.query("select version()");
      assert.match(v.rows[0].version, /^PostgreSQL 17/);
      await client.query("create table t (name text)");
      await client.query("insert into t values ('runwhp')");
      assert.equal((await client.query("select name from t")).rows[0].name, "runwhp");
    } finally {
      await client.end();
    }
  } finally {
    await pg.stop();
  }
});

test("mysql", T, async () => {
  const t0 = performance.now();
  const my = await new MySqlContainer(images.MYSQL).start();
  images.timing("node mysql start", t0);
  try {
    const conn = await mysql.createConnection({
      host: my.getHost(),
      port: my.getPort(),
      user: my.getUsername(),
      password: my.getUserPassword(),
      database: my.getDatabase(),
      // MySQL 8.4 authenticates with caching_sha2_password, whose first
      // login over plain TCP needs the server's public key.
      allowPublicKeyRetrieval: true,
    });
    try {
      const [v] = await conn.query("select version() as v");
      assert.match(v[0].v, /^8\.4/);
      await conn.query("create table t (name varchar(20))");
      await conn.query("insert into t values ('runwhp')");
      const [rows] = await conn.query("select name from t");
      assert.equal(rows[0].name, "runwhp");
    } finally {
      await conn.end();
    }
  } finally {
    await my.stop();
  }
});

test("kafka", T, async () => {
  const t0 = performance.now();
  const kafka = await new KafkaContainer(images.KAFKA).start();
  images.timing("node kafka start", t0);
  try {
    const client = new Kafka({
      clientId: "runwhp",
      brokers: [`${kafka.getHost()}:${kafka.getMappedPort(9093)}`],
      logLevel: logLevel.WARN,
    });
    const topic = `runwhp-${randomUUID()}`;
    const admin = client.admin();
    await admin.connect();
    await admin.createTopics({ topics: [{ topic, numPartitions: 1 }], waitForLeaders: true });
    await admin.disconnect();

    const producer = client.producer();
    await producer.connect();
    await producer.send({ topic, messages: [{ key: "k", value: "hello kafka" }] });
    await producer.disconnect();

    const consumer = client.consumer({ groupId: "runwhp" });
    await consumer.connect();
    await consumer.subscribe({ topic, fromBeginning: true });
    const got = await new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error("no message in 30 s")), 30_000);
      consumer.run({
        eachMessage: async ({ message }) => {
          clearTimeout(timer);
          resolve(message.value.toString());
        },
      });
    });
    await consumer.disconnect();
    assert.equal(got, "hello kafka");
  } finally {
    await kafka.stop();
  }
});

test("redis", T, async () => {
  const redis = await new RedisContainer(images.REDIS).start();
  try {
    const client = createClient({ url: redis.getConnectionUrl() });
    await client.connect();
    try {
      assert.equal(await client.ping(), "PONG");
      await client.set("runwhp", "tc-node");
      assert.equal(await client.get("runwhp"), "tc-node");
    } finally {
      await client.quit();
    }
  } finally {
    await redis.stop();
  }
});
