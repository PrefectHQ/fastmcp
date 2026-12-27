//! Replays the client ID metadata document vectors that Python `FastMCP`
//! wrote, through the public API.

#![expect(
    clippy::unwrap_used,
    reason = "test helpers fail the test the same way the tests do"
)]

use fastmcp_oauth::cimd::{CimdDocument, is_cimd_client_id};
use serde_json::Value;

fn golden() -> Value {
    serde_json::from_str(include_str!("golden/cimd.json")).unwrap()
}

/// What Python's `CIMDDocument` made of a vector's document: its
/// `model_dump`, or `None` when it refused the document.
fn parsed(document: &Value) -> Option<Value> {
    let document = CimdDocument::from_json(document.to_string().as_bytes()).ok()?;
    Some(serde_json::to_value(document).unwrap())
}

#[test]
fn every_document_parses_and_dumps_as_python_does() {
    let golden = golden();
    let records = golden["documents"].as_array().unwrap();
    let mismatches: Vec<&Value> = records
        .iter()
        .filter(|record| parsed(&record["document"]) != record.get("parsed").cloned())
        .map(|record| &record["name"])
        .collect();
    assert_eq!((records.len(), mismatches), (35, Vec::<&Value>::new()));
}

#[test]
fn every_client_id_is_recognized_as_python_recognizes_it() {
    let golden = golden();
    let records = golden["client_ids"].as_array().unwrap();
    let mismatches: Vec<&Value> = records
        .iter()
        .filter(|record| {
            Some(is_cimd_client_id(record["client_id"].as_str().unwrap()))
                != record["cimd"].as_bool()
        })
        .map(|record| &record["client_id"])
        .collect();
    assert_eq!((records.len(), mismatches), (11, Vec::<&Value>::new()));
}

#[test]
fn a_parsed_document_reads_back_from_its_own_json() {
    let golden = golden();
    let document = parsed(&golden["documents"][0]["document"]).unwrap();
    let again: CimdDocument = serde_json::from_value(document.clone()).unwrap();
    assert_eq!(serde_json::to_value(again).unwrap(), document);
}
