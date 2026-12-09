package io.paymesh.model;

import java.util.List;

/**
 * One of a dispute's defence reasons (Adyen). The evidence names one as {@code defense_reason} and
 * gives each file one of its document types in {@code document_types}. A {@code required} or
 * {@code one_or_more} document must be sent unless it is available or the reason is satisfied.
 */
public class DisputeDefenseReason extends ApiResource {
  private String object;
  private String code;
  private boolean satisfied;
  private List<Document> documents;

  public String getObject() {
    return object;
  }

  /** The provider's code, sent as {@code defense_reason}. */
  public String getCode() {
    return code;
  }

  /** The provider already has what this reason needs. */
  public boolean isSatisfied() {
    return satisfied;
  }

  public List<Document> getDocuments() {
    return documents;
  }

  /** A document type the reason takes. */
  public static final class Document {
    private String code;
    private DisputeDocumentRequirement requirement;
    private boolean available;

    /** The provider's document type, used in {@code document_types}. */
    public String getCode() {
      return code;
    }

    /** {@link DisputeDocumentRequirement#UNKNOWN} for values newer than this SDK. */
    public DisputeDocumentRequirement getRequirement() {
      return requirement;
    }

    /** The provider already holds such a document for this dispute. */
    public boolean isAvailable() {
      return available;
    }
  }
}
