package runwhp.clients;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.Socket;
import java.nio.charset.StandardCharsets;
import java.sql.Connection;
import java.sql.DriverManager;
import java.sql.ResultSet;
import java.sql.Statement;
import java.time.Duration;
import java.util.List;
import java.util.Properties;
import java.util.UUID;
import org.apache.kafka.clients.consumer.ConsumerConfig;
import org.apache.kafka.clients.consumer.ConsumerRecords;
import org.apache.kafka.clients.consumer.KafkaConsumer;
import org.apache.kafka.clients.producer.KafkaProducer;
import org.apache.kafka.clients.producer.ProducerConfig;
import org.apache.kafka.clients.producer.ProducerRecord;
import org.apache.kafka.common.serialization.StringDeserializer;
import org.apache.kafka.common.serialization.StringSerializer;
import org.junit.jupiter.api.BeforeAll;
import org.junit.jupiter.api.MethodOrderer;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.api.TestMethodOrder;
import org.testcontainers.containers.GenericContainer;
import org.testcontainers.containers.wait.strategy.Wait;
import org.testcontainers.kafka.KafkaContainer;
import org.testcontainers.mysql.MySQLContainer;
import org.testcontainers.postgresql.PostgreSQLContainer;

/** Testcontainers' modules: databases and a broker, through their clients. */
@TestMethodOrder(MethodOrderer.MethodName.class)
class ModulesTest {
    @BeforeAll
    static void ready() {
        Images.ready();
    }

    private static String query(String url, String user, String password, String... sql) throws Exception {
        try (Connection conn = DriverManager.getConnection(url, user, password); Statement st = conn.createStatement()) {
            for (int i = 0; i < sql.length - 1; i++) {
                st.execute(sql[i]);
            }
            try (ResultSet rs = st.executeQuery(sql[sql.length - 1])) {
                assertTrue(rs.next(), sql[sql.length - 1]);
                return rs.getString(1);
            }
        }
    }

    @Test
    void postgres() throws Exception {
        try (PostgreSQLContainer pg = new PostgreSQLContainer(Images.POSTGRES)) {
            long t0 = System.nanoTime();
            pg.start();
            Images.timing("java postgres start", t0);
            assertTrue(query(pg.getJdbcUrl(), pg.getUsername(), pg.getPassword(), "select version()").startsWith("PostgreSQL 17"));
            assertEquals("runwhp", query(pg.getJdbcUrl(), pg.getUsername(), pg.getPassword(),
                    "create table t (name text)", "insert into t values ('runwhp')", "select name from t"));
        }
    }

    @Test
    void mysql() throws Exception {
        try (MySQLContainer my = new MySQLContainer(Images.MYSQL)) {
            long t0 = System.nanoTime();
            my.start();
            Images.timing("java mysql start", t0);
            Images.slow(my, t0);
            assertTrue(query(my.getJdbcUrl(), my.getUsername(), my.getPassword(), "select version()").startsWith("8.4"));
            assertEquals("runwhp", query(my.getJdbcUrl(), my.getUsername(), my.getPassword(),
                    "create table t (name varchar(20))", "insert into t values ('runwhp')", "select name from t"));
        }
    }

    @Test
    void kafka() throws Exception {
        try (KafkaContainer kafka = new KafkaContainer(Images.KAFKA)) {
            long t0 = System.nanoTime();
            kafka.start();
            Images.timing("java kafka start", t0);
            String topic = "runwhp-" + UUID.randomUUID();
            Properties p = new Properties();
            p.put(ProducerConfig.BOOTSTRAP_SERVERS_CONFIG, kafka.getBootstrapServers());
            try (KafkaProducer<String, String> producer = new KafkaProducer<>(p, new StringSerializer(), new StringSerializer())) {
                producer.send(new ProducerRecord<>(topic, "k", "hello kafka")).get();
            }
            Properties c = new Properties();
            c.put(ConsumerConfig.BOOTSTRAP_SERVERS_CONFIG, kafka.getBootstrapServers());
            c.put(ConsumerConfig.GROUP_ID_CONFIG, "runwhp");
            c.put(ConsumerConfig.AUTO_OFFSET_RESET_CONFIG, "earliest");
            try (KafkaConsumer<String, String> consumer = new KafkaConsumer<>(c, new StringDeserializer(), new StringDeserializer())) {
                consumer.subscribe(List.of(topic));
                long deadline = System.currentTimeMillis() + 30_000;
                String got = null;
                while (got == null && System.currentTimeMillis() < deadline) {
                    ConsumerRecords<String, String> records = consumer.poll(Duration.ofMillis(500));
                    for (var r : records) {
                        got = r.value();
                    }
                }
                assertEquals("hello kafka", got);
            }
        }
    }

    /** Redis has no module of Testcontainers' own in Java: its protocol, by hand. */
    @Test
    void redis() throws Exception {
        try (GenericContainer<?> redis = new GenericContainer<>(Images.REDIS)
                .withExposedPorts(6379)
                .waitingFor(Wait.forLogMessage(".*Ready to accept connections.*", 1))) {
            redis.start();
            try (Socket s = new Socket(redis.getHost(), redis.getMappedPort(6379))) {
                s.setSoTimeout(10_000);
                OutputStream out = s.getOutputStream();
                BufferedReader in = new BufferedReader(new InputStreamReader(s.getInputStream(), StandardCharsets.UTF_8));
                out.write("PING\r\n".getBytes(StandardCharsets.UTF_8));
                assertEquals("+PONG", in.readLine());
                out.write("SET runwhp tc-java\r\n".getBytes(StandardCharsets.UTF_8));
                assertEquals("+OK", in.readLine());
                out.write("GET runwhp\r\n".getBytes(StandardCharsets.UTF_8));
                assertEquals("$7", in.readLine());
                assertEquals("tc-java", in.readLine());
            }
        }
    }
}
