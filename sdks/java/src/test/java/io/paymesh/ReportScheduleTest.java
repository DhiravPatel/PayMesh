package io.paymesh;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertFalse;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import io.paymesh.model.DeletedObject;
import io.paymesh.model.ReportRecipient;
import io.paymesh.model.ReportRun;
import io.paymesh.model.ReportSchedule;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;
import java.util.regex.Pattern;
import org.junit.jupiter.api.AfterEach;
import org.junit.jupiter.api.BeforeEach;
import org.junit.jupiter.api.Test;

class ReportScheduleTest {
  private static final Pattern UUID_V4 =
      Pattern.compile("^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$");
  private static final String SCHEDULE =
      "{\"id\":\"rps_1\",\"object\":\"report_schedule\",\"kind\":\"summary\",\"name\":\"Weekly sales\",\"frequency\":\"weekly\",\"weekday\":1,"
        + "\"hour\":9,\"currency\":\"INR\",\"recipients\":[\"usr_1\"],\"status\":\"active\",\"next_run_at\":\"2026-12-21T03:30:00Z\","
        + "\"livemode\":false,\"created_at\":\"2026-12-14T00:00:00Z\",\"updated_at\":\"2026-12-14T00:00:00Z\"}";
  private static final String PAUSED =
      "{\"id\":\"rps_1\",\"object\":\"report_schedule\",\"kind\":\"export\",\"name\":\"Month end\",\"frequency\":\"monthly\",\"month_day\":1,"
        + "\"hour\":0,\"objects\":[\"payments\",\"refunds\"],\"format\":\"jsonl\",\"recipients\":[\"usr_1\"],\"status\":\"paused\",\"next_run_at\":null,"
        + "\"livemode\":false,\"created_at\":\"2026-12-14T00:00:00Z\",\"updated_at\":\"2026-12-14T01:00:00Z\"}";

  private TestServer server;
  private PayMeshClient client;

  @BeforeEach
  void setUp() throws Exception {
    server = new TestServer();
    client = PayMeshClient.builder().apiKey("sk_test_123").baseUrl(server.url()).build();
  }

  @AfterEach
  void tearDown() {
    server.close();
  }

  private static String run(String id, String extra) {
    return "{\"id\":\"" + id + "\",\"object\":\"report_run\",\"schedule_id\":\"rps_1\",\"period_from\":\"2026-12-07T00:00:00Z\","
        + "\"period_to\":\"2026-12-14T00:00:00Z\",\"manual\":false,\"status\":\"sent\",\"recipients\":1,"
        + "\"created_at\":\"2026-12-14T03:30:00Z\",\"sent_at\":\"2026-12-14T03:30:05Z\"" + extra + "}";
  }

  private String call(int i) {
    TestServer.Recorded r = server.request(i);
    return r.method + " " + r.path + (r.rawQuery == null || r.rawQuery.isEmpty() ? "" : "?" + r.rawQuery);
  }

  @Test
  void reportSchedules() {
    server.json(201, SCHEDULE)
        .json(200, "{\"object\":\"list\",\"data\":[" + SCHEDULE + "],\"has_more\":false,\"next_cursor\":null}")
        .json(200, SCHEDULE)
        .json(200, PAUSED)
        .json(200, SCHEDULE)
        .json(200, SCHEDULE)
        .json(201, "{\"id\":\"rpr_3\",\"object\":\"report_run\",\"schedule_id\":\"rps_1\",\"period_from\":\"2026-12-07T00:00:00Z\","
            + "\"period_to\":\"2026-12-14T00:00:00Z\",\"manual\":true,\"status\":\"pending\",\"export_id\":\"exp_1\",\"recipients\":0,"
            + "\"created_at\":\"2026-12-14T05:00:00Z\",\"sent_at\":null}")
        .json(200, "{\"object\":\"list\",\"data\":[" + run("rpr_2", "") + "],\"has_more\":true,\"next_cursor\":\"rpr_2\"}")
        .json(200, "{\"object\":\"list\",\"data\":[" + run("rpr_1", ",\"status\":\"failed\",\"error\":\"no recipient may see it\"")
            + "],\"has_more\":false,\"next_cursor\":\"rpr_1\"}")
        .json(200, "{\"id\":\"rps_1\",\"object\":\"report_schedule\",\"deleted\":true}");

    Map<String, Object> create = new LinkedHashMap<>();
    create.put("kind", "summary");
    create.put("name", "Weekly sales");
    create.put("frequency", "weekly");
    create.put("weekday", 1);
    create.put("hour", 8);
    create.put("currency", "INR");
    create.put("recipients", Arrays.asList("usr_1", "usr_2"));
    ReportSchedule s = client.admin().reportSchedules().create(create, RequestOptions.builder().idempotencyKey("rps-1").build());
    assertEquals("rps_1", s.getId());
    assertEquals("summary", s.getKind());
    assertEquals("weekly", s.getFrequency());
    assertEquals(Integer.valueOf(1), s.getWeekday());
    assertNull(s.getMonthDay());
    assertEquals(9, s.getHour());
    assertEquals(Arrays.asList("usr_1"), s.getRecipients());
    assertEquals("2026-12-21T03:30:00Z", s.getNextRunAt());
    assertEquals(201, s.getLastResponse().getStatusCode());

    Map<String, Object> page = new LinkedHashMap<>();
    page.put("limit", 20);
    PagedList<ReportSchedule> list = client.admin().reportSchedules().list(page);
    assertEquals("Weekly sales", list.getData().get(0).getName());
    assertFalse(list.hasMore());

    assertEquals("rps_1", client.admin().reportSchedules().retrieve("rps_1").getId());

    Map<String, Object> pause = new LinkedHashMap<>();
    pause.put("status", "paused");
    ReportSchedule paused = client.admin().reportSchedules().update("rps_1", pause);
    assertEquals("paused", paused.getStatus());
    assertNull(paused.getNextRunAt());
    assertEquals(0, paused.getHour());
    assertEquals(Integer.valueOf(1), paused.getMonthDay());
    assertEquals(Arrays.asList("payments", "refunds"), paused.getObjects());
    assertEquals("jsonl", paused.getFormat());

    Map<String, Object> every = new LinkedHashMap<>();
    every.put("name", "Daily");
    every.put("frequency", "daily");
    every.put("weekday", 3);
    every.put("month_day", 15);
    every.put("hour", 0);
    every.put("currency", "USD");
    every.put("objects", Arrays.asList("invoices"));
    every.put("format", "csv");
    every.put("recipients", Arrays.asList("usr_3"));
    every.put("status", "active");
    client.admin().reportSchedules().update("rps_1", every);

    Map<String, Object> accountCurrency = new LinkedHashMap<>();
    accountCurrency.put("currency", "");
    client.admin().reportSchedules().update("rps_1", accountCurrency);

    ReportRun sent = client.admin().reportSchedules().send("rps_1", RequestOptions.builder().idempotencyKey("send-1").build());
    assertEquals("rpr_3", sent.getId());
    assertTrue(sent.isManual());
    assertEquals("pending", sent.getStatus());
    assertEquals("exp_1", sent.getExportId());
    assertEquals("rps_1", sent.getScheduleId());
    assertNull(sent.getSentAt());
    assertEquals(201, sent.getLastResponse().getStatusCode());

    Map<String, Object> runsPage = new LinkedHashMap<>();
    runsPage.put("limit", 1);
    List<ReportRun> runs = new ArrayList<>();
    for (ReportRun r : client.admin().reportSchedules().listRuns("rps_1", runsPage).autoPagingIterable()) {
      runs.add(r);
    }
    assertEquals(2, runs.size());
    assertEquals("rpr_2", runs.get(0).getId());
    assertEquals("2026-12-14T03:30:05Z", runs.get(0).getSentAt());
    assertEquals("failed", runs.get(1).getStatus());
    assertEquals("no recipient may see it", runs.get(1).getError());
    assertEquals(1, runs.get(1).getRecipients());

    DeletedObject d = client.admin().reportSchedules().delete("rps_1");
    assertEquals("rps_1", d.getId());
    assertEquals("report_schedule", d.getObject());
    assertTrue(d.isDeleted());

    assertEquals("POST /v1/admin/report_schedules", call(0));
    assertEquals("{\"kind\":\"summary\",\"name\":\"Weekly sales\",\"frequency\":\"weekly\",\"weekday\":1,\"hour\":8,\"currency\":\"INR\","
        + "\"recipients\":[\"usr_1\",\"usr_2\"]}", server.request(0).body);
    assertEquals("rps-1", server.request(0).header("Idempotency-Key"));
    assertEquals("GET /v1/admin/report_schedules?limit=20", call(1));
    assertEquals("GET /v1/admin/report_schedules/rps_1", call(2));
    assertEquals("PATCH /v1/admin/report_schedules/rps_1", call(3));
    assertEquals("{\"status\":\"paused\"}", server.request(3).body);
    assertEquals("PATCH /v1/admin/report_schedules/rps_1", call(4));
    assertEquals("{\"name\":\"Daily\",\"frequency\":\"daily\",\"weekday\":3,\"month_day\":15,\"hour\":0,\"currency\":\"USD\","
        + "\"objects\":[\"invoices\"],\"format\":\"csv\",\"recipients\":[\"usr_3\"],\"status\":\"active\"}", server.request(4).body);
    assertEquals("PATCH /v1/admin/report_schedules/rps_1", call(5));
    assertEquals("{\"currency\":\"\"}", server.request(5).body);
    assertEquals("POST /v1/admin/report_schedules/rps_1/send", call(6));
    assertEquals("{}", server.request(6).body);
    assertEquals("send-1", server.request(6).header("Idempotency-Key"));
    assertEquals("GET /v1/admin/report_schedules/rps_1/runs?limit=1", call(7));
    assertEquals("GET /v1/admin/report_schedules/rps_1/runs?limit=1&starting_after=rpr_2", call(8));
    assertEquals("DELETE /v1/admin/report_schedules/rps_1", call(9));
    assertEquals("", server.request(9).body);

    for (int i = 0; i < 10; i++) {
      TestServer.Recorded r = server.request(i);
      assertEquals("Bearer sk_test_123", r.header("Authorization"));
      String key = r.header("Idempotency-Key");
      if (r.method.equals("GET")) {
        assertNull(key, "request " + i);
      } else {
        assertTrue(key != null, "request " + i);
        if (i == 3 || i == 4 || i == 5 || i == 9) {
          assertTrue(UUID_V4.matcher(key).matches(), key);
        }
      }
    }
  }

  @Test
  void reportRecipients() {
    server.json(200, "{\"object\":\"list\",\"data\":[{\"id\":\"usr_1\",\"object\":\"report_recipient\",\"name\":\"Asha\",\"email\":\"asha@example.com\","
        + "\"role\":\"owner\"},{\"id\":\"usr_2\",\"object\":\"report_recipient\",\"email\":\"ravi@example.com\",\"role\":\"finance\"}],"
        + "\"has_more\":false,\"next_cursor\":null}");
    PagedList<ReportRecipient> page = client.admin().reportSchedules().listRecipients("export");
    assertEquals(2, page.getData().size());
    assertEquals("usr_1", page.getData().get(0).getId());
    assertEquals("Asha", page.getData().get(0).getName());
    assertEquals("asha@example.com", page.getData().get(0).getEmail());
    assertNull(page.getData().get(1).getName());
    assertEquals("finance", page.getData().get(1).getRole());
    assertFalse(page.hasMore());
    assertEquals("GET /v1/admin/report_recipients?kind=export", call(0));
    assertNull(server.request(0).header("Idempotency-Key"));
  }
}
