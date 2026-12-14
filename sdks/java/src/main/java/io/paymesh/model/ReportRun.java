package io.paymesh.model;

/** One report sent by a report schedule ({@code rpr_...}). */
public class ReportRun extends ApiResource {
  private String id;
  private String object;
  private String scheduleId;
  private String periodFrom;
  private String periodTo;
  private boolean manual;
  private String status;
  private String exportId;
  private int recipients;
  private String error;
  private String createdAt;
  private String sentAt;

  public String getId() {
    return id;
  }

  public String getObject() {
    return object;
  }

  public String getScheduleId() {
    return scheduleId;
  }

  public String getPeriodFrom() {
    return periodFrom;
  }

  public String getPeriodTo() {
    return periodTo;
  }

  /** True when sent with "send now", besides the schedule. */
  public boolean isManual() {
    return manual;
  }

  /** {@code pending}, {@code sent} or {@code failed}. */
  public String getStatus() {
    return status;
  }

  /** Export reports only. */
  public String getExportId() {
    return exportId;
  }

  /** How many members it was e-mailed to. */
  public int getRecipients() {
    return recipients;
  }

  /** Why it was not sent. */
  public String getError() {
    return error;
  }

  public String getCreatedAt() {
    return createdAt;
  }

  /** Null until it is sent. */
  public String getSentAt() {
    return sentAt;
  }
}
