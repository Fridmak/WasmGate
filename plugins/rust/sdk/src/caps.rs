//! Capability bits, named for policy declarations.
//!
//! Every constant is the ABI v4 bit from [`wg_common::v4`]. A guest that does
//! not declare a bit never receives the matching IN section and the kernel
//! refuses the matching OUT section.

pub use wg_common::v4::{
    CAP_BLOB as BLOB, CAP_BODY_REPLACE as BODY_REPLACE, CAP_CONN_INFO as CONN_INFO,
    CAP_HEADER_INDEX as HEADER_INDEX, CAP_HEADER_OPS as HEADER_OPS,
    CAP_HTTP_HEADERS as HTTP_HEADERS, CAP_LIFECYCLE as LIFECYCLE, CAP_MUTATION as MUTATION,
    CAP_OPAQUE as OPAQUE, CAP_OVERLAP as OVERLAP, CAP_RATE_COUNTERS as RATE_COUNTERS,
    CAP_SPANS as SPANS, CAP_SSE_EVENTS as SSE_EVENTS, CAP_START_LINE as START_LINE,
    CAP_STATE_IN as STATE_IN, CAP_STATE_OUT as STATE_OUT,
};

/// No capabilities.
pub const NONE: i64 = 0;
