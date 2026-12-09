package io.paymesh.model;

/** A postal address. */
public final class Address {
  private String line1;
  private String line2;
  private String city;
  private String state;
  private String postalCode;
  private String country;

  public String getLine1() {
    return line1;
  }

  public String getLine2() {
    return line2;
  }

  public String getCity() {
    return city;
  }

  public String getState() {
    return state;
  }

  public String getPostalCode() {
    return postalCode;
  }

  /** ISO 3166-1 alpha-2. */
  public String getCountry() {
    return country;
  }
}
