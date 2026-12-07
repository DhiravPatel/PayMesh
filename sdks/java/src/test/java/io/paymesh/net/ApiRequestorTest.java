package io.paymesh.net;

import static org.junit.jupiter.api.Assertions.assertEquals;
import static org.junit.jupiter.api.Assertions.assertNull;
import static org.junit.jupiter.api.Assertions.assertTrue;

import java.time.Duration;
import java.time.Instant;
import java.util.concurrent.ThreadLocalRandom;
import org.junit.jupiter.api.Test;
import org.junit.jupiter.params.ParameterizedTest;
import org.junit.jupiter.params.provider.CsvSource;

class ApiRequestorTest {
  @Test
  void backoffIsExponentialWithFullJitterCappedAtEightSeconds() {
    assertEquals(Duration.ZERO, ApiRequestor.backoff(0, 0));
    assertEquals(Duration.ofMillis(250), ApiRequestor.backoff(1, 0.25)); // 0.25 * 1 s
    assertEquals(Duration.ofMillis(2000), ApiRequestor.backoff(2, 1.0)); // ceiling 500 ms * 2^2
    assertEquals(Duration.ofSeconds(8), ApiRequestor.backoff(10, 1.0)); // capped
    assertEquals(Duration.ofSeconds(8), ApiRequestor.backoff(1000, 1.0)); // no overflow
    for (int i = 0; i < 1000; i++) {
      double r = ThreadLocalRandom.current().nextDouble();
      assertTrue(ApiRequestor.backoff(0, r).toMillis() < 500);
      assertTrue(ApiRequestor.backoff(1, r).toMillis() < 1000);
      assertTrue(ApiRequestor.backoff(5, r).toMillis() < 8000);
    }
  }

  @Test
  void retryAfterIsHonouredUpToSixtySeconds() {
    long now = Instant.parse("2026-12-04T00:00:00Z").toEpochMilli();
    assertEquals(Duration.ofSeconds(3), ApiRequestor.retryAfter("3", now));
    assertEquals(Duration.ofMillis(1500), ApiRequestor.retryAfter(" 1.5 ", now));
    assertEquals(Duration.ZERO, ApiRequestor.retryAfter("0", now));
    assertEquals(Duration.ofSeconds(60), ApiRequestor.retryAfter("60", now));
    assertEquals(Duration.ofSeconds(5), ApiRequestor.retryAfter("Fri, 04 Dec 2026 00:00:05 GMT", now));
    assertEquals(Duration.ZERO, ApiRequestor.retryAfter("Thu, 03 Dec 2026 23:59:00 GMT", now));
    assertNull(ApiRequestor.retryAfter("61", now));
    assertNull(ApiRequestor.retryAfter("3600", now));
    assertNull(ApiRequestor.retryAfter("Fri, 04 Dec 2026 02:00:00 GMT", now));
    assertNull(ApiRequestor.retryAfter("-5", now));
    assertNull(ApiRequestor.retryAfter("NaN", now));
    assertNull(ApiRequestor.retryAfter("garbage", now));
    assertNull(ApiRequestor.retryAfter("", now));
    assertNull(ApiRequestor.retryAfter(null, now));
  }

  @ParameterizedTest
  @CsvSource({
    "http://h:8080, http://h:8080",
    "http://h:8080/, http://h:8080",
    "http://h:8080/v1, http://h:8080",
    "http://h:8080/v1/, http://h:8080",
    "https://x.com/pm/, https://x.com/pm",
    "https://x.com/pm/v1, https://x.com/pm",
  })
  void baseUrlNormalisation(String in, String want) {
    assertEquals(want, ApiRequestor.normaliseBaseUrl(in));
  }
}
