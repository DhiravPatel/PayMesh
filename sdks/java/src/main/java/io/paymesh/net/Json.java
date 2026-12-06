package io.paymesh.net;

import com.fasterxml.jackson.annotation.JsonAutoDetect;
import com.fasterxml.jackson.annotation.JsonInclude;
import com.fasterxml.jackson.annotation.PropertyAccessor;
import com.fasterxml.jackson.databind.DeserializationFeature;
import com.fasterxml.jackson.databind.ObjectMapper;
import com.fasterxml.jackson.databind.PropertyNamingStrategies;
import com.fasterxml.jackson.databind.SerializationFeature;

/**
 * Shared Jackson configuration: snake_case, unknown properties ignored (additive API changes),
 * unknown enum values mapped to {@code UNKNOWN}, nulls omitted on output.
 */
public final class Json {
  public static final ObjectMapper MAPPER = create();

  private Json() {}

  public static ObjectMapper create() {
    ObjectMapper m = new ObjectMapper();
    m.setPropertyNamingStrategy(PropertyNamingStrategies.SNAKE_CASE);
    m.setSerializationInclusion(JsonInclude.Include.NON_NULL);
    m.configure(DeserializationFeature.FAIL_ON_UNKNOWN_PROPERTIES, false);
    m.configure(DeserializationFeature.READ_UNKNOWN_ENUM_VALUES_USING_DEFAULT_VALUE, true);
    m.configure(SerializationFeature.FAIL_ON_EMPTY_BEANS, false);
    // Map fields directly; getters/setters are for callers only.
    m.setVisibility(PropertyAccessor.GETTER, JsonAutoDetect.Visibility.NONE);
    m.setVisibility(PropertyAccessor.IS_GETTER, JsonAutoDetect.Visibility.NONE);
    m.setVisibility(PropertyAccessor.SETTER, JsonAutoDetect.Visibility.NONE);
    m.setVisibility(PropertyAccessor.FIELD, JsonAutoDetect.Visibility.ANY);
    return m;
  }
}
