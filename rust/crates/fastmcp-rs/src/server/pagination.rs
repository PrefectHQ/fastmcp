//! Cursor pagination for the list methods.
//!
//! A cursor is the base64 of the decimal offset where the next page starts.
//! The registries are frozen while the server runs, so an offset stays valid
//! between requests.

use std::num::NonZeroUsize;

use base64::{Engine, engine::general_purpose::STANDARD};

use crate::ProtocolError;

/// One page of `items` starting at `cursor`, and the cursor for the page
/// after it.  With no page size the whole list is one page.
pub(crate) fn paginate<T>(
    items: Vec<T>,
    cursor: Option<&str>,
    page_size: Option<NonZeroUsize>,
) -> Result<(Vec<T>, Option<String>), ProtocolError> {
    let start = cursor.map(decode).transpose()?.unwrap_or(0);
    let end = page_size.map_or(items.len(), |size| start.saturating_add(size.get()));
    let next = (end < items.len()).then(|| encode(end));
    Ok((
        items
            .into_iter()
            .skip(start)
            .take(end.saturating_sub(start))
            .collect(),
        next,
    ))
}

fn encode(offset: usize) -> String {
    STANDARD.encode(offset.to_string())
}

fn decode(cursor: &str) -> Result<usize, ProtocolError> {
    STANDARD
        .decode(cursor)
        .ok()
        .and_then(|bytes| String::from_utf8(bytes).ok())
        .and_then(|text| text.parse().ok())
        .ok_or_else(|| ProtocolError::invalid_params(format!("invalid cursor: {cursor}")))
}

#[cfg(test)]
mod tests {
    use std::num::NonZeroUsize;

    use rstest::rstest;

    use super::{encode, paginate};

    #[rstest]
    #[case::no_page_size(None, None, vec![1, 2, 3, 4, 5], None)]
    #[case::first_page(None, Some(2), vec![1, 2], Some(2))]
    #[case::middle_page(Some(2), Some(2), vec![3, 4], Some(4))]
    #[case::last_page(Some(4), Some(2), vec![5], None)]
    #[case::exact_end(Some(3), Some(2), vec![4, 5], None)]
    #[case::past_the_end(Some(9), Some(2), vec![], None)]
    #[case::past_the_end_unpaged(Some(9), None, vec![], None)]
    fn pages_follow_the_cursor(
        #[case] offset: Option<usize>,
        #[case] page_size: Option<usize>,
        #[case] page: Vec<i32>,
        #[case] next: Option<usize>,
    ) {
        let cursor = offset.map(encode);

        let page_size = page_size.and_then(NonZeroUsize::new);

        let result = paginate(vec![1, 2, 3, 4, 5], cursor.as_deref(), page_size).ok();

        assert_eq!(result, Some((page, next.map(encode))));
    }

    #[rstest]
    #[case::not_base64("%%%")]
    #[case::not_utf8("/w==")]
    #[case::not_a_number("YWJj")]
    fn a_malformed_cursor_is_invalid_params(#[case] cursor: &str) {
        let error = paginate(vec![1], Some(cursor), None)
            .err()
            .map(|e| e.code());

        assert_eq!(error, Some(-32602));
    }
}
