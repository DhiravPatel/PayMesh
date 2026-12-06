package io.paymesh;

import com.sun.net.httpserver.HttpExchange;
import com.sun.net.httpserver.HttpServer;
import java.io.IOException;
import java.io.OutputStream;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.nio.charset.StandardCharsets;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Deque;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Map;

/** Scripted local HTTP server: replays queued responses and records every request. */
final class TestServer implements AutoCloseable {
  static final class Reply {
    final int status;
    final String body;
    final Map<String, String> headers;
    final boolean drop;

    Reply(int status, String body, Map<String, String> headers, boolean drop) {
      this.status = status;
      this.body = body;
      this.headers = headers;
      this.drop = drop;
    }
  }

  static final class Recorded {
    final String method;
    final String path;
    final String rawQuery;
    final Map<String, String> headers;
    final String body;

    Recorded(String method, String path, String rawQuery, Map<String, String> headers, String body) {
      this.method = method;
      this.path = path;
      this.rawQuery = rawQuery;
      this.headers = headers;
      this.body = body;
    }

    String header(String name) {
      return headers.get(name.toLowerCase());
    }
  }

  private final HttpServer server;
  private final Deque<Reply> replies = new ArrayDeque<>();
  final List<Recorded> requests = Collections.synchronizedList(new ArrayList<>());

  TestServer() throws IOException {
    server = HttpServer.create(new InetSocketAddress(InetAddress.getLoopbackAddress(), 0), 0);
    server.createContext("/", this::handle);
    server.start();
  }

  String url() {
    return "http://127.0.0.1:" + server.getAddress().getPort();
  }

  TestServer json(int status, String body, String... headerPairs) {
    Map<String, String> h = new LinkedHashMap<>();
    h.put("Content-Type", "application/json");
    h.put("PayMesh-Request-Id", "req_hdr");
    for (int i = 0; i + 1 < headerPairs.length; i += 2) {
      h.put(headerPairs[i], headerPairs[i + 1]);
    }
    synchronized (replies) {
      replies.add(new Reply(status, body, h, false));
    }
    return this;
  }

  TestServer error(int status, String type, String code, String... headerPairs) {
    return json(status, "{\"error\":{\"type\":\"" + type + "\",\"code\":\"" + code + "\",\"message\":\"msg " + code + "\"}}", headerPairs);
  }

  /** Closes the connection without sending a response. */
  TestServer drop() {
    synchronized (replies) {
      replies.add(new Reply(0, null, null, true));
    }
    return this;
  }

  Recorded request(int i) {
    return requests.get(i);
  }

  private void handle(HttpExchange ex) throws IOException {
    Map<String, String> headers = new LinkedHashMap<>();
    ex.getRequestHeaders().forEach((k, v) -> headers.put(k.toLowerCase(), String.join(",", v)));
    String body = new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
    requests.add(new Recorded(ex.getRequestMethod(), ex.getRequestURI().getRawPath(), ex.getRequestURI().getRawQuery(), headers, body));
    Reply r;
    synchronized (replies) {
      r = replies.poll();
    }
    if (r == null) {
      r = new Reply(500, "{\"error\":{\"type\":\"api_error\",\"code\":\"no_reply_queued\"}}", Collections.emptyMap(), false);
    }
    if (r.drop) {
      ex.close(); // no response headers: the server closes the connection
      return;
    }
    byte[] out = r.body == null ? new byte[0] : r.body.getBytes(StandardCharsets.UTF_8);
    r.headers.forEach((k, v) -> ex.getResponseHeaders().add(k, v));
    ex.sendResponseHeaders(r.status, out.length == 0 ? -1 : out.length);
    try (OutputStream os = ex.getResponseBody()) {
      os.write(out);
    }
  }

  @Override
  public void close() {
    server.stop(0);
  }
}
