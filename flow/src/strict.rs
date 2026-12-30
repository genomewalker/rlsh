//! JSON is also evidence for checks. Reject ambiguous fields before a map
//! can silently replace an earlier value, including in nested records.
use serde::de::{self, Deserialize, Deserializer, MapAccess, SeqAccess, Visitor};
use serde_json::{Map, Value};
use std::fmt;

pub struct Unique(pub Value);

impl<'de> Deserialize<'de> for Unique {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        d.deserialize_any(Fields)
    }
}
struct Fields;
impl<'de> Visitor<'de> for Fields {
    type Value = Unique;
    fn expecting(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.write_str("JSON with unique fields")
    }
    fn visit_map<A: MapAccess<'de>>(self, mut map: A) -> Result<Unique, A::Error> {
        let mut out = Map::new();
        while let Some(k) = map.next_key::<String>()? {
            if out.contains_key(&k) {
                return Err(de::Error::custom("duplicate JSON field"));
            }
            out.insert(k, map.next_value::<Unique>()?.0);
        }
        Ok(Unique(Value::Object(out)))
    }
    fn visit_seq<A: SeqAccess<'de>>(self, mut seq: A) -> Result<Unique, A::Error> {
        let mut out = vec![];
        while let Some(Unique(v)) = seq.next_element()? {
            out.push(v);
        }
        Ok(Unique(Value::Array(out)))
    }
    fn visit_str<E>(self, s: &str) -> Result<Unique, E> {
        Ok(Unique(s.into()))
    }
    fn visit_unit<E>(self) -> Result<Unique, E> {
        Ok(Unique(Value::Null))
    }
    fn visit_bool<E>(self, x: bool) -> Result<Unique, E> {
        Ok(Unique(x.into()))
    }
    fn visit_i64<E>(self, x: i64) -> Result<Unique, E> {
        Ok(Unique(x.into()))
    }
    fn visit_u64<E>(self, x: u64) -> Result<Unique, E> {
        Ok(Unique(x.into()))
    }
    fn visit_f64<E: de::Error>(self, x: f64) -> Result<Unique, E> {
        if x.abs() >= 9007199254740992. {
            return Err(E::custom("floating-point value outside safe range"));
        }
        Ok(Unique(x.into()))
    }
}
