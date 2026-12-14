package io.paymesh.model;

import java.util.List;

/**
 * A report schedule ({@code rps_...}): a summary of the business, or an export of the records,
 * e-mailed to members of the account for the last day, week or month in the account's time zone.
 */
public class ReportSchedule extends ApiResource {
  private String id;
  private String object;
  private String kind;
  private String name;
  private String frequency;
  private Integer weekday;
  private Integer monthDay;
  private int hour;
  private String currency;
  private List<String> objects;
  private String format;
  private List<String> recipients;
  private String status;
  private String nextRunAt;
  private boolean livemode;
  private String createdAt;
  private String updatedAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  /**
   * {@code summary} (sales, refunds, disputes, customers, payment methods and failures) or
   * {@code export} (an export of the records, linked in the e-mail).
   */
  public String getKind() {
    return kind;
  }

  public String getName() {
    return name;
  }

  /** {@code daily}, {@code weekly} or {@code monthly}. */
  public String getFrequency() {
    return frequency;
  }

  /** Weekly only: 1 is Monday, 7 Sunday. */
  public Integer getWeekday() {
    return weekday;
  }

  /** Monthly only: 1 to 28. */
  public Integer getMonthDay() {
    return monthDay;
  }

  /** The hour it is sent (0 to 23), in the account's time zone. */
  public int getHour() {
    return hour;
  }

  /** Summary only. */
  public String getCurrency() {
    return currency;
  }

  /** Export only: what it holds, e.g. {@code payments}, {@code refunds}. */
  public List<String> getObjects() {
    return objects;
  }

  /** Export only: {@code csv} or {@code jsonl}. */
  public String getFormat() {
    return format;
  }

  /** Members of the account, by user id ({@code usr_...}). */
  public List<String> getRecipients() {
    return recipients;
  }

  /** {@code active} or {@code paused}. */
  public String getStatus() {
    return status;
  }

  /** When the next report is sent; null while paused. */
  public String getNextRunAt() {
    return nextRunAt;
  }

  public boolean isLivemode() {
    return livemode;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  public String getUpdatedAt() {
    return updatedAt;
  }
}
