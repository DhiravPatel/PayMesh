package io.paymesh.model;

import java.util.List;
import java.util.Map;

/** Saved or submitted dispute evidence. */
public final class DisputeEvidence {
  private List<String> fileIds;
  private Map<String, String> evidence;
  private Map<String, String> fileTypes;
  private String defenseReason;
  private Map<String, String> documentTypes;
  private Boolean handledExternally;
  private String submittedBy;
  private String acceptedBy;
  private String submissionPendingSince;
  private String acceptPendingSince;

  public List<String> getFileIds() {
    return fileIds;
  }

  /** Text fields by name. */
  public Map<String, String> getEvidence() {
    return evidence;
  }

  /** What each file shows, by file ID. */
  public Map<String, String> getFileTypes() {
    return fileTypes;
  }

  /** The provider's defence reason chosen for this answer, or null. */
  public String getDefenseReason() {
    return defenseReason;
  }

  /** The provider's document type of each file, by file ID, or null. */
  public Map<String, String> getDocumentTypes() {
    return documentTypes;
  }

  /** The merchant answered in the provider's dashboard: PayMesh sent nothing. */
  public boolean isHandledExternally() {
    return Boolean.TRUE.equals(handledExternally);
  }

  public String getSubmittedBy() {
    return submittedBy;
  }

  public String getAcceptedBy() {
    return acceptedBy;
  }

  /** The provider has not confirmed the submission yet. */
  public String getSubmissionPendingSince() {
    return submissionPendingSince;
  }

  /** The provider has not confirmed the acceptance yet. */
  public String getAcceptPendingSince() {
    return acceptPendingSince;
  }
}
