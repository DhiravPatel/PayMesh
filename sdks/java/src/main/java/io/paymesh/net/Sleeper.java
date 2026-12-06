package io.paymesh.net;

import java.time.Duration;

/** Waits between retries. Replaceable for tests. */
@FunctionalInterface
public interface Sleeper {
  Sleeper DEFAULT = d -> Thread.sleep(d.toMillis());

  void sleep(Duration duration) throws InterruptedException;
}
