package io.paymesh.model;

import java.util.List;

/** How a dispute can be answered through PayMesh. Present on a single dispute that needs a response. */
public final class DisputeAnswer {
  private boolean evidence;
  private boolean accept;
  private List<String> fileTypes;
  private boolean oneFilePerType;
  private boolean fileRequired;
  private int maxText;
  private long maxFileBytes;
  private boolean defenseReasons;
  private boolean noText;
  private List<String> contentTypes;

  /** PayMesh can send evidence to the provider. If not, answer in the provider's dashboard. */
  public boolean isEvidence() {
    return evidence;
  }

  /** PayMesh can accept the dispute at the provider. */
  public boolean isAccept() {
    return accept;
  }

  /** File types the provider has a place for. */
  public List<String> getFileTypes() {
    return fileTypes;
  }

  public boolean isOneFilePerType() {
    return oneFilePerType;
  }

  /** Text alone is not enough. */
  public boolean isFileRequired() {
    return fileRequired;
  }

  /** Most characters of text, all fields together. */
  public int getMaxText() {
    return maxText;
  }

  /** Most bytes of files, all files together. */
  public long getMaxFileBytes() {
    return maxFileBytes;
  }

  /**
   * The evidence needs a {@code defense_reason} from {@code disputes().listDefenseReasons(id)} and a
   * document type for each file ({@code document_types}).
   */
  public boolean isDefenseReasons() {
    return defenseReasons;
  }

  /** The provider takes documents only; evidence text is refused. */
  public boolean isNoText() {
    return noText;
  }

  /** File content types the provider takes. Empty or null means every type PayMesh accepts. */
  public List<String> getContentTypes() {
    return contentTypes;
  }
}
