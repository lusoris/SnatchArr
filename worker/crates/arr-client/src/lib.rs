// SPDX-FileCopyrightText: 2026 lusoris <lusoris@pm.me>
//
// SPDX-License-Identifier: EUPL-1.2

//! Minimal *arr REST client for snatching. Only what a snatch run needs: the wanted lists
//! (`wanted/missing`, `wanted/cutoff`), search commands, command status, the queue size and
//! `system/status`. Every request has a timeout, bounded retries, and the product User-Agent.

#![cfg_attr(
    test,
    allow(
        clippy::unwrap_used,
        clippy::expect_used,
        clippy::indexing_slicing,
        clippy::cast_possible_truncation,
        clippy::cast_sign_loss,
        clippy::arithmetic_side_effects
    )
)]

use std::collections::BTreeMap;
use std::sync::{Arc, OnceLock};
use std::time::Duration;

use serde::{Deserialize, Serialize};
use snatch_core::{Candidate, Target};
use time::{Date, Month, OffsetDateTime, UtcOffset};
use url::Url;

/// *arr application family and API generation.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Kind {
    /// Sonarr v4 (`/api/v3`, episodes).
    Sonarr,
    /// Radarr v5 (`/api/v3`, movies).
    Radarr,
    /// Lidarr (`/api/v1`, albums).
    Lidarr,
    /// Readarr (`/api/v1`, books).
    Readarr,
    /// Whisparr v2 (Sonarr-shaped, `/api/v3`).
    WhisparrV2,
    /// Whisparr v3 / Eros (Radarr-shaped, `/api/v3`).
    WhisparrV3,
}

impl Kind {
    /// API path prefix for this kind.
    #[must_use]
    pub const fn api_prefix(self) -> &'static str {
        match self {
            Self::Lidarr | Self::Readarr => "/api/v1",
            Self::Sonarr | Self::Radarr | Self::WhisparrV2 | Self::WhisparrV3 => "/api/v3",
        }
    }

    /// Entity type name stored in processed memory and history.
    #[must_use]
    pub const fn entity_type(self) -> &'static str {
        match self {
            Self::Sonarr | Self::WhisparrV2 => "episode",
            Self::Radarr | Self::WhisparrV3 => "movie",
            Self::Lidarr => "album",
            Self::Readarr => "book",
        }
    }

    /// Metrics label for this application kind.
    #[must_use]
    pub const fn app_label(self) -> &'static str {
        match self {
            Self::Sonarr => "sonarr",
            Self::Radarr => "radarr",
            Self::Lidarr => "lidarr",
            Self::Readarr => "readarr",
            Self::WhisparrV2 => "whisparr_v2",
            Self::WhisparrV3 => "whisparr_v3",
        }
    }
}

/// Receives metrics observations for *arr HTTP requests.
pub trait RequestObserver: std::fmt::Debug + Send + Sync + 'static {
    /// Called when an HTTP request finishes or fails.
    fn on_request(
        &self,
        app: Kind,
        operation: &'static str,
        duration: Duration,
        error: Option<&Error>,
    );
}

/// Which wanted list to walk.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Wanted {
    /// Monitored items without a file.
    Missing,
    /// Items below their quality cutoff.
    Cutoff,
}

impl Wanted {
    const fn path(self) -> &'static str {
        match self {
            Self::Missing => "wanted/missing",
            Self::Cutoff => "wanted/cutoff",
        }
    }
}

/// Which Radarr release date decides "future" for the skip-unreleased filter.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RadarrRelease {
    /// `physicalRelease` (newtarr default).
    Physical,
    /// `digitalRelease`.
    Digital,
    /// `inCinemas`.
    Cinema,
}

/// Client errors.
#[derive(Debug, thiserror::Error)]
pub enum Error {
    /// Transport-level failure (DNS, connect, timeout, TLS setup). The message carries the
    /// whole source chain because `reqwest::Error` alone prints only "builder error".
    #[error("arr: transport: {}", error_chain(.0))]
    Transport(#[from] reqwest::Error),
    /// Non-2xx after retries.
    #[error("arr: {method} {path}: HTTP {status}: {body}")]
    Status {
        /// HTTP method.
        method: &'static str,
        /// Request path.
        path: String,
        /// Status code.
        status: u16,
        /// Truncated response body.
        body: String,
    },
    /// Body could not be decoded.
    #[error("arr: decode {path}: {source}")]
    Decode {
        /// Request path.
        path: String,
        /// Underlying error.
        source: serde_json::Error,
    },
    /// Base URL invalid.
    #[error("arr: invalid base url: {0}")]
    BaseUrl(#[from] url::ParseError),
    /// Endpoint is not supported by this *arr application kind.
    #[error("arr: season_totals unsupported for kind {}", .0.app_label())]
    UnsupportedKind(Kind),
    /// User-Agent is not a valid HTTP field value.
    #[error("arr: user agent: {0}")]
    UserAgent(#[from] reqwest::header::InvalidHeaderValue),
}

impl Error {
    /// Maps the error to a fixed metrics class label:
    /// timeout, connect, status_4xx, status_5xx, decode.
    #[must_use]
    pub fn error_class(&self) -> &'static str {
        match self {
            Self::Transport(e) => {
                if e.is_timeout() {
                    "timeout"
                } else {
                    "connect"
                }
            }
            Self::Status { status, .. } => {
                if (400..=499).contains(status) {
                    "status_4xx"
                } else {
                    "status_5xx"
                }
            }
            Self::Decode { .. } => "decode",
            Self::BaseUrl(_) | Self::UnsupportedKind(_) => "connect",
            Self::UserAgent(_) => "connect",
        }
    }
}

/// Client options.
#[derive(Debug, Clone)]
pub struct Options {
    /// Per-request timeout.
    pub timeout: Duration,
    /// Attempts per request (>= 1) on 5xx/429/transport errors.
    pub attempts: u32,
    /// Base backoff between attempts (doubles each retry, capped at 8x).
    pub backoff: Duration,
    /// User-Agent header.
    pub user_agent: String,
    /// Optional metrics observer.
    pub observer: Option<Arc<dyn RequestObserver>>,
}

impl Default for Options {
    fn default() -> Self {
        Self {
            timeout: Duration::from_secs(30),
            attempts: 3,
            backoff: Duration::from_millis(500),
            user_agent: "SnatchArr/1.0 (https://github.com/lusoris/SnatchArr)".to_owned(),
            observer: None,
        }
    }
}

/// One paged wanted-list response, normalised to [`Candidate`]s.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct WantedPage {
    /// 1-based page number echoed by the server.
    pub page: u32,
    /// Page size echoed by the server.
    pub page_size: u32,
    /// Total records across all pages.
    pub total_records: u32,
    /// Items on this page.
    pub records: Vec<Candidate>,
}

/// Result of `POST /command` or `GET /command/{id}`.
#[derive(Debug, Clone, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct CommandStatus {
    /// Command id.
    pub id: i64,
    /// Command name.
    #[serde(default)]
    pub name: String,
    /// `queued`, `started`, `completed`, `failed`, `aborted`, `cancelled`, `orphaned`.
    #[serde(default)]
    pub status: String,
}

impl CommandStatus {
    /// Whether the command reached a terminal state.
    #[must_use]
    pub fn is_terminal(&self) -> bool {
        matches!(
            self.status.as_str(),
            "completed" | "failed" | "aborted" | "cancelled" | "orphaned"
        )
    }
}

/// `GET /system/status` subset.
#[derive(Debug, Clone, PartialEq, Eq, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct SystemStatus {
    /// Application name.
    #[serde(default)]
    pub app_name: String,
    /// Version string.
    #[serde(default)]
    pub version: String,
}

/// An authenticated client for one instance.
#[derive(Debug, Clone)]
pub struct ArrClient {
    http: reqwest::Client,
    base: Url,
    api_key: String,
    kind: Kind,
    opts: Options,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct Paged<T> {
    page: u32,
    page_size: u32,
    total_records: u32,
    records: Vec<T>,
}

/// Bounds for the queue walk (HISS-02).
const QUEUE_PAGE_SIZE: u32 = 500;
const MAX_QUEUE_PAGES: u32 = 10;

/// The entity id fields a queue or history record may carry, one per *arr family.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct BusyLike {
    episode_id: Option<i64>,
    movie_id: Option<i64>,
    album_id: Option<i64>,
    book_id: Option<i64>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct MonitoredParent {
    #[serde(default)]
    monitored: bool,
    #[serde(default)]
    tags: Vec<i32>,
    quality_profile_id: Option<i32>,
}

/// Deserializes a JSON array or `null` into a `Vec<T>`, treating `null` as an empty vector.
fn null_vec<'de, D, T>(de: D) -> Result<Vec<T>, D::Error>
where
    D: serde::Deserializer<'de>,
    T: Deserialize<'de>,
{
    Ok(Option::<Vec<T>>::deserialize(de)?.unwrap_or_default())
}

/// Lenient `GET /api/v3/series/{id}` payload carrying season statistics for dynamic search.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct SeriesSeasons {
    #[serde(default, deserialize_with = "null_vec")]
    seasons: Vec<SeasonInfo>,
}

/// One season entry from `GET /api/v3/series/{id}`, tolerating missing or null fields.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct SeasonInfo {
    #[serde(default)]
    season_number: Option<i32>,
    #[serde(default)]
    statistics: Option<SeasonStatistics>,
}

/// Season statistics from `GET /api/v3/series/{id}`, tolerating missing or null counts.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct SeasonStatistics {
    #[serde(default)]
    total_episode_count: Option<i64>,
}

/// The author of a book. Chaptarr keeps a tag list and a quality profile per format beside the
/// general ones; the other forks document only the general ones (contract tests: `foreign`).
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct AuthorParent {
    #[serde(default)]
    monitored: bool,
    #[serde(default)]
    tags: Vec<i32>,
    quality_profile_id: Option<i32>,
    #[serde(default)]
    audiobook_tags: Vec<i32>,
    #[serde(default)]
    ebook_tags: Vec<i32>,
    audiobook_quality_profile_id: Option<i32>,
    ebook_quality_profile_id: Option<i32>,
}

/// The tag ids and quality profile ids of a parent record, for the policy filter.
#[derive(Default)]
struct Labels {
    tags: Vec<i32>,
    profiles: Vec<i32>,
}

impl Labels {
    fn of(tags: Vec<i32>, profiles: impl IntoIterator<Item = Option<i32>>) -> Self {
        let mut tags = tags;
        tags.sort_unstable();
        tags.dedup();
        let mut profiles: Vec<i32> = profiles.into_iter().flatten().collect();
        profiles.sort_unstable();
        profiles.dedup();
        Self { tags, profiles }
    }
}

impl From<&MonitoredParent> for Labels {
    fn from(p: &MonitoredParent) -> Self {
        Self::of(p.tags.clone(), [p.quality_profile_id])
    }
}

impl From<&AuthorParent> for Labels {
    fn from(a: &AuthorParent) -> Self {
        let tags = [&a.tags, &a.audiobook_tags, &a.ebook_tags]
            .into_iter()
            .flatten()
            .copied()
            .collect();
        Self::of(
            tags,
            [
                a.quality_profile_id,
                a.audiobook_quality_profile_id,
                a.ebook_quality_profile_id,
            ],
        )
    }
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct EpisodeLike {
    id: i64,
    series_id: i64,
    season_number: i32,
    episode_number: i32,
    #[serde(default)]
    title: String,
    #[serde(default, with = "time::serde::rfc3339::option")]
    air_date_utc: Option<OffsetDateTime>,
    #[serde(default)]
    monitored: bool,
    series: Option<MonitoredParent>,
}

/// A Whisparr v2 scene. Whisparr numbers no episodes and sends no air time: a scene carries the
/// day it was released (`releaseDate`, a `DateOnly`).
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct SceneLike {
    id: i64,
    series_id: i64,
    season_number: i32,
    #[serde(default)]
    title: String,
    release_date: Option<DateOnly>,
    #[serde(default)]
    monitored: bool,
    series: Option<MonitoredParent>,
}

/// A `DateOnly` as Whisparr v2 writes it (`"2020-01-02"`, its `STJDateOnlyConverter`) and as
/// its spec documents it (an object with `year`, `month` and `day`).
#[derive(Deserialize)]
#[serde(untagged)]
enum DateOnly {
    Text(#[serde(with = "date_only_text")] Date),
    Parts { year: i32, month: u32, day: u32 },
}

time::serde::format_description!(date_only_text, Date, "[year]-[month]-[day]");

impl DateOnly {
    /// Midnight UTC of the day; `None` for a day that does not exist.
    fn unix(&self) -> Option<i64> {
        let day = match *self {
            Self::Text(day) => day,
            Self::Parts { year, month, day } => Date::from_calendar_date(
                year,
                Month::try_from(u8::try_from(month).ok()?).ok()?,
                u8::try_from(day).ok()?,
            )
            .ok()?,
        };
        Some(day.midnight().assume_utc().unix_timestamp())
    }
}

/// A Whisparr v3 movie or scene: one `releaseDate` instead of Radarr's three release dates.
#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct WhisparrMovieLike {
    id: i64,
    #[serde(default)]
    title: String,
    #[serde(default)]
    year: i32,
    #[serde(default)]
    monitored: bool,
    #[serde(default, with = "time::serde::rfc3339::option")]
    release_date: Option<OffsetDateTime>,
    #[serde(default)]
    tags: Vec<i32>,
    quality_profile_id: Option<i32>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct MovieLike {
    id: i64,
    #[serde(default)]
    title: String,
    #[serde(default)]
    year: i32,
    #[serde(default)]
    monitored: bool,
    #[serde(default, with = "time::serde::rfc3339::option")]
    physical_release: Option<OffsetDateTime>,
    #[serde(default, with = "time::serde::rfc3339::option")]
    digital_release: Option<OffsetDateTime>,
    #[serde(default, with = "time::serde::rfc3339::option")]
    in_cinemas: Option<OffsetDateTime>,
    /// Whether the movie has reached its minimum availability (#350).
    is_available: Option<bool>,
    #[serde(default)]
    tags: Vec<i32>,
    quality_profile_id: Option<i32>,
}

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
struct ChildLike {
    id: i64,
    #[serde(default)]
    title: String,
    #[serde(default)]
    monitored: bool,
    #[serde(default, with = "time::serde::rfc3339::option")]
    release_date: Option<OffsetDateTime>,
    artist_id: Option<i64>,
    author_id: Option<i64>,
    artist: Option<MonitoredParent>,
    author: Option<AuthorParent>,
}

#[derive(Serialize)]
#[serde(rename_all = "camelCase")]
struct CommandBody<'a> {
    name: &'static str,
    #[serde(skip_serializing_if = "Option::is_none")]
    episode_ids: Option<&'a [i64]>,
    #[serde(skip_serializing_if = "Option::is_none")]
    series_id: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    season_number: Option<i32>,
    #[serde(skip_serializing_if = "Option::is_none")]
    movie_ids: Option<&'a [i64]>,
    #[serde(skip_serializing_if = "Option::is_none")]
    album_ids: Option<&'a [i64]>,
    #[serde(skip_serializing_if = "Option::is_none")]
    artist_id: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    book_ids: Option<&'a [i64]>,
    #[serde(skip_serializing_if = "Option::is_none")]
    author_id: Option<i64>,
}

impl<'a> CommandBody<'a> {
    const fn empty(name: &'static str) -> Self {
        Self {
            name,
            episode_ids: None,
            series_id: None,
            season_number: None,
            movie_ids: None,
            album_ids: None,
            artist_id: None,
            book_ids: None,
            author_id: None,
        }
    }

    fn for_target(kind: Kind, t: &'a Target) -> Self {
        match t {
            Target::Episodes {
                series_id: _,
                items,
            } => Self {
                episode_ids: Some(items),
                ..Self::empty("EpisodeSearch")
            },
            Target::Season {
                series_id, season, ..
            } => Self {
                series_id: Some(*series_id),
                season_number: Some(*season),
                ..Self::empty("SeasonSearch")
            },
            Target::Series { series_id, .. } => Self {
                series_id: Some(*series_id),
                ..Self::empty("SeriesSearch")
            },
            Target::Items { items } => match kind {
                Kind::Lidarr => Self {
                    album_ids: Some(items),
                    ..Self::empty("AlbumSearch")
                },
                Kind::Readarr => Self {
                    book_ids: Some(items),
                    ..Self::empty("BookSearch")
                },
                Kind::Sonarr | Kind::WhisparrV2 => Self {
                    episode_ids: Some(items),
                    ..Self::empty("EpisodeSearch")
                },
                Kind::Radarr | Kind::WhisparrV3 => Self {
                    movie_ids: Some(items),
                    ..Self::empty("MoviesSearch")
                },
            },
            Target::Artist { artist_id, .. } => Self {
                artist_id: Some(*artist_id),
                ..Self::empty("ArtistSearch")
            },
            Target::Author { author_id, .. } => Self {
                author_id: Some(*author_id),
                ..Self::empty("AuthorSearch")
            },
        }
    }
}

const MAX_BODY_IN_ERROR: usize = 256;

/// Renders an error followed by every `source()` below it, joined with ": ".
fn error_chain(err: &(dyn std::error::Error + 'static)) -> String {
    let mut out = err.to_string();
    let mut cur = err.source();
    // Bounded: a pathological cycle must not spin forever.
    for _ in 0..16 {
        let Some(next) = cur else { break };
        out.push_str(": ");
        out.push_str(&next.to_string());
        cur = next.source();
    }
    out
}

/// Mozilla's root bundle, parsed once. It is added as *extra* roots, so the OS store is
/// still honoured when present, but a container without `ca-certificates` (or a scratch
/// image) no longer fails at client construction with "No CA certificates were loaded".
fn bundled_roots() -> &'static [reqwest::Certificate] {
    static ROOTS: OnceLock<Vec<reqwest::Certificate>> = OnceLock::new();
    ROOTS.get_or_init(|| {
        webpki_root_certs::TLS_SERVER_ROOT_CERTS
            .iter()
            .filter_map(|der| reqwest::Certificate::from_der(der).ok())
            .collect()
    })
}

impl ArrClient {
    /// Builds a client for one instance.
    pub fn new(kind: Kind, base_url: &str, api_key: &str, opts: Options) -> Result<Self, Error> {
        let base = Url::parse(base_url.trim_end_matches('/'))?;
        let user_agent = reqwest::header::HeaderValue::from_bytes(opts.user_agent.as_bytes())?;
        let mut builder = reqwest::Client::builder()
            .timeout(opts.timeout)
            .user_agent(user_agent);
        for cert in bundled_roots() {
            builder = builder.add_root_certificate(cert.clone());
        }
        let http = builder.build()?;
        Ok(Self {
            http,
            base,
            api_key: api_key.to_owned(),
            kind,
            opts,
        })
    }

    /// The instance kind.
    #[must_use]
    pub const fn kind(&self) -> Kind {
        self.kind
    }

    fn url(&self, path: &str, query: &[(&str, String)]) -> Result<Url, Error> {
        let mut u = self.base.clone();
        let joined = format!(
            "{}{}/{}",
            u.path().trim_end_matches('/'),
            self.kind.api_prefix(),
            path
        );
        u.set_path(&joined);
        if !query.is_empty() {
            let mut q = u.query_pairs_mut();
            for (k, v) in query {
                q.append_pair(k, v);
            }
        }
        Ok(u)
    }

    async fn send(
        &self,
        req: reqwest::RequestBuilder,
        method: &'static str,
        path: &str,
    ) -> Result<String, Error> {
        let mut delay = self.opts.backoff;
        let attempts = self.opts.attempts.max(1);
        let mut last: Option<Error> = None;
        for attempt in 1..=attempts {
            let Some(cloned) = req.try_clone() else { break };
            match cloned.header("X-Api-Key", &self.api_key).send().await {
                Ok(resp) => {
                    let status = resp.status();
                    let body = resp.text().await.unwrap_or_default();
                    if status.is_success() {
                        return Ok(body);
                    }
                    let err = Error::Status {
                        method,
                        path: path.to_owned(),
                        status: status.as_u16(),
                        body: body.chars().take(MAX_BODY_IN_ERROR).collect(),
                    };
                    let retryable = status.as_u16() == 429 || status.is_server_error();
                    if !retryable || attempt == attempts {
                        return Err(err);
                    }
                    last = Some(err);
                }
                Err(e) => {
                    if attempt == attempts {
                        return Err(Error::Transport(e));
                    }
                    last = Some(Error::Transport(e));
                }
            }
            tracing::debug!(method, path, attempt, "arr: retrying");
            tokio::time::sleep(delay).await;
            delay = delay
                .saturating_mul(2)
                .min(self.opts.backoff.saturating_mul(8));
        }
        Err(last.unwrap_or(Error::Status {
            method,
            path: path.to_owned(),
            status: 0,
            body: String::new(),
        }))
    }

    async fn request<T, Fut>(&self, operation: &'static str, fut: Fut) -> Result<T, Error>
    where
        Fut: std::future::Future<Output = Result<T, Error>>,
    {
        let start = std::time::Instant::now();
        let res = fut.await;
        let duration = start.elapsed();
        if let Some(obs) = &self.opts.observer {
            obs.on_request(self.kind, operation, duration, res.as_ref().err());
        }
        res
    }

    async fn get_json<T: serde::de::DeserializeOwned>(
        &self,
        operation: &'static str,
        path: &str,
        query: &[(&str, String)],
    ) -> Result<T, Error> {
        self.request(operation, async {
            let url = self.url(path, query)?;
            let body = self.send(self.http.get(url), "GET", path).await?;
            serde_json::from_str(&body).map_err(|source| Error::Decode {
                path: path.to_owned(),
                source,
            })
        })
        .await
    }

    /// `GET system/status`.
    pub async fn system_status(&self) -> Result<SystemStatus, Error> {
        self.get_json("system_status", "system/status", &[]).await
    }

    /// Total items in the download queue (`GET queue?page=1&pageSize=1`).
    pub async fn queue_total(&self) -> Result<u32, Error> {
        let p: Paged<serde_json::Value> = self
            .get_json(
                "queue",
                "queue",
                &[("page", "1".to_owned()), ("pageSize", "1".to_owned())],
            )
            .await?;
        Ok(p.total_records)
    }

    /// Ids that are already on their way and must not be searched again: everything in
    /// the download queue plus, when `grab_hours > 0`, everything the *arr grabbed within
    /// that window (`GET history/since?eventType=1`). Sorted and deduplicated.
    pub async fn busy_ids(&self, grab_hours: u32) -> Result<Vec<i64>, Error> {
        let mut ids = self.queue_ids().await?;
        if grab_hours > 0 {
            ids.extend(self.grabbed_since(grab_hours).await?);
        }
        ids.sort_unstable();
        ids.dedup();
        Ok(ids)
    }

    async fn queue_ids(&self) -> Result<Vec<i64>, Error> {
        let mut ids = Vec::new();
        for page in 1..=MAX_QUEUE_PAGES {
            let query = [
                ("page", page.to_string()),
                ("pageSize", QUEUE_PAGE_SIZE.to_string()),
            ];
            let p: Paged<BusyLike> = self.get_json("queue", "queue", &query).await?;
            let fetched = p.records.len();
            ids.extend(p.records.iter().filter_map(|r| self.busy_id(r)));
            if fetched < QUEUE_PAGE_SIZE as usize {
                break;
            }
        }
        Ok(ids)
    }

    async fn grabbed_since(&self, hours: u32) -> Result<Vec<i64>, Error> {
        let since = since_rfc3339(OffsetDateTime::now_utc(), hours);
        let query = [("date", since), ("eventType", "1".to_owned())];
        let records: Vec<BusyLike> = self.get_json("history", "history/since", &query).await?;
        Ok(records.iter().filter_map(|r| self.busy_id(r)).collect())
    }

    fn busy_id(&self, r: &BusyLike) -> Option<i64> {
        match self.kind {
            Kind::Sonarr | Kind::WhisparrV2 => r.episode_id,
            Kind::Radarr | Kind::WhisparrV3 => r.movie_id,
            Kind::Lidarr => r.album_id,
            Kind::Readarr => r.book_id,
        }
    }

    /// One page of a wanted list, normalised to candidates.
    pub async fn wanted_page(
        &self,
        wanted: Wanted,
        page: u32,
        page_size: u32,
        release: RadarrRelease,
    ) -> Result<WantedPage, Error> {
        let mut query = vec![
            ("page", page.to_string()),
            ("pageSize", page_size.to_string()),
        ];
        if matches!(self.kind, Kind::Sonarr | Kind::WhisparrV2) {
            query.push(("includeSeries", "true".to_owned()));
        }
        if matches!(self.kind, Kind::Lidarr) {
            query.push(("includeArtist", "true".to_owned()));
        }
        if matches!(self.kind, Kind::Readarr) {
            query.push(("includeAuthor", "true".to_owned()));
        }
        let path = wanted.path();
        match self.kind {
            Kind::Sonarr => {
                let p: Paged<EpisodeLike> = self.get_json("wanted", path, &query).await?;
                Ok(page_of(p, episode_candidate))
            }
            Kind::WhisparrV2 => {
                let p: Paged<SceneLike> = self.get_json("wanted", path, &query).await?;
                Ok(page_of(p, scene_candidate))
            }
            Kind::Radarr => {
                let p: Paged<MovieLike> = self.get_json("wanted", path, &query).await?;
                Ok(page_of(p, |m| movie_candidate(m, release)))
            }
            Kind::WhisparrV3 => {
                let p: Paged<WhisparrMovieLike> = self.get_json("wanted", path, &query).await?;
                Ok(page_of(p, whisparr_movie_candidate))
            }
            Kind::Lidarr | Kind::Readarr => {
                let p: Paged<ChildLike> = self.get_json("wanted", path, &query).await?;
                Ok(page_of(p, child_candidate))
            }
        }
    }

    /// Dispatches the search command for a target (`POST command`).
    pub async fn search(&self, target: &Target) -> Result<CommandStatus, Error> {
        self.request("command", async {
            let body = CommandBody::for_target(self.kind, target);
            let url = self.url("command", &[])?;
            let text = self
                .send(self.http.post(url).json(&body), "POST", "command")
                .await?;
            serde_json::from_str(&text).map_err(|source| Error::Decode {
                path: "command".to_owned(),
                source,
            })
        })
        .await
    }

    /// Polls a command (`GET command/{id}`).
    pub async fn command_status(&self, id: i64) -> Result<CommandStatus, Error> {
        self.get_json("command_status", &format!("command/{id}"), &[])
            .await
    }

    /// Fetches per-season total episode counts (`GET series/{series_id}`) for Sonarr or
    /// Whisparr v2, keeping regular seasons (`>= 1`) with positive `u32` episode totals.
    pub async fn season_totals(&self, series_id: i64) -> Result<BTreeMap<i32, u32>, Error> {
        if !matches!(self.kind, Kind::Sonarr | Kind::WhisparrV2) {
            return Err(Error::UnsupportedKind(self.kind));
        }
        let series: SeriesSeasons = self
            .get_json("series", &format!("series/{series_id}"), &[])
            .await?;
        let mut totals = BTreeMap::new();
        for s in series.seasons {
            let Some(num) = s.season_number.filter(|&n| n >= 1) else {
                continue;
            };
            let Some(total) = s
                .statistics
                .and_then(|st| st.total_episode_count)
                .and_then(|c| u32::try_from(c).ok())
                .filter(|&c| c > 0)
            else {
                continue;
            };
            totals.insert(num, total);
        }
        Ok(totals)
    }
}

fn since_rfc3339(now: OffsetDateTime, hours: u32) -> String {
    let format =
        time::macros::format_description!("[year]-[month]-[day]T[hour]:[minute]:[second]Z");
    let now = now.to_offset(UtcOffset::UTC);
    let shifted = now
        .checked_sub(time::Duration::hours(i64::from(hours)))
        .unwrap_or(now);
    shifted
        .format(format)
        .or_else(|_| now.format(format))
        .unwrap_or_default()
}

fn page_of<T>(p: Paged<T>, map: impl Fn(T) -> Candidate) -> WantedPage {
    WantedPage {
        page: p.page,
        page_size: p.page_size,
        total_records: p.total_records,
        records: p.records.into_iter().map(map).collect(),
    }
}

/// Maps a Sonarr wanted episode to a candidate grouped by series and season. The episode is
/// monitored only when its series is too; season totals stay unknown until the executor reads
/// them in dynamic mode.
fn episode_candidate(e: EpisodeLike) -> Candidate {
    let parent_monitored = e.series.as_ref().is_none_or(|s| s.monitored);
    let labels = e.series.as_ref().map(Labels::from).unwrap_or_default();
    Candidate {
        id: e.id,
        group: e.series_id,
        season: Some(e.season_number),
        title: format!(
            "S{:02}E{:02} {}",
            e.season_number, e.episode_number, e.title
        ),
        release_unix: e.air_date_utc.map(|d| d.unix_timestamp()),
        monitored: e.monitored && parent_monitored,
        available: None,
        tags: labels.tags,
        profiles: labels.profiles,
        season_episode_count: None,
        season_wanted: 0,
    }
}

/// Maps a Whisparr v2 wanted scene to a candidate grouped by site (series) and season, the
/// same shape as [`episode_candidate`].
fn scene_candidate(s: SceneLike) -> Candidate {
    let parent_monitored = s.series.as_ref().is_none_or(|p| p.monitored);
    let labels = s.series.as_ref().map(Labels::from).unwrap_or_default();
    Candidate {
        id: s.id,
        group: s.series_id,
        season: Some(s.season_number),
        title: s.title,
        release_unix: s.release_date.as_ref().and_then(DateOnly::unix),
        monitored: s.monitored && parent_monitored,
        available: None,
        tags: labels.tags,
        profiles: labels.profiles,
        season_episode_count: None,
        season_wanted: 0,
    }
}

/// Maps a Radarr wanted movie to a candidate, dated by the release type the policy names.
fn movie_candidate(m: MovieLike, release: RadarrRelease) -> Candidate {
    let date = match release {
        RadarrRelease::Physical => m.physical_release,
        RadarrRelease::Digital => m.digital_release,
        RadarrRelease::Cinema => m.in_cinemas,
    };
    let available = m.is_available;
    let mut c = titled_movie(
        m.id,
        m.title,
        m.year,
        date,
        m.monitored,
        Labels::of(m.tags, [m.quality_profile_id]),
    );
    c.available = available;
    c
}

fn whisparr_movie_candidate(m: WhisparrMovieLike) -> Candidate {
    let labels = Labels::of(m.tags, [m.quality_profile_id]);
    titled_movie(m.id, m.title, m.year, m.release_date, m.monitored, labels)
}

/// Builds a movie-family candidate that is its own group, titled `Title (Year)` when the year
/// is known.
fn titled_movie(
    id: i64,
    title: String,
    year: i32,
    date: Option<OffsetDateTime>,
    monitored: bool,
    labels: Labels,
) -> Candidate {
    Candidate {
        id,
        group: id,
        season: None,
        title: if year > 0 {
            format!("{title} ({year})")
        } else {
            title
        },
        release_unix: date.map(|d| d.unix_timestamp()),
        monitored,
        available: None,
        tags: labels.tags,
        profiles: labels.profiles,
        season_episode_count: None,
        season_wanted: 0,
    }
}

/// Maps a Lidarr album or a Readarr-family book to a candidate grouped by its artist or
/// author, falling back to its own id when the parent is absent.
fn child_candidate(c: ChildLike) -> Candidate {
    let parent_monitored = match (&c.artist, &c.author) {
        (Some(artist), _) => artist.monitored,
        (None, Some(author)) => author.monitored,
        (None, None) => true,
    };
    let labels = match (&c.artist, &c.author) {
        (Some(artist), _) => Labels::from(artist),
        (None, Some(author)) => Labels::from(author),
        (None, None) => Labels::default(),
    };
    Candidate {
        id: c.id,
        group: c.artist_id.or(c.author_id).unwrap_or(c.id),
        season: None,
        title: c.title,
        release_unix: c.release_date.map(|d| d.unix_timestamp()),
        monitored: c.monitored && parent_monitored,
        available: None,
        tags: labels.tags,
        profiles: labels.profiles,
        season_episode_count: None,
        season_wanted: 0,
    }
}

#[cfg(test)]
mod contract_tests;

#[cfg(test)]
mod tests {
    #[derive(Debug, thiserror::Error)]
    #[error("outer")]
    struct Outer(#[source] Inner);

    #[derive(Debug, thiserror::Error)]
    #[error("inner cause")]
    struct Inner;

    #[test]
    fn error_chain_joins_sources() {
        assert_eq!(super::error_chain(&Outer(Inner)), "outer: inner cause");
        assert!(super::bundled_roots().len() > 100);
    }

    use super::*;
    use wiremock::matchers::{body_partial_json, header, method, path, query_param};
    use wiremock::{Mock, MockServer, ResponseTemplate};

    fn opts() -> Options {
        Options {
            timeout: Duration::from_secs(2),
            attempts: 3,
            backoff: Duration::from_millis(5),
            ..Options::default()
        }
    }

    #[tokio::test]
    async fn sonarr_wanted_missing_maps_episodes_and_parent_monitoring() {
        let server = MockServer::start().await;
        Mock::given(method("GET"))
            .and(path("/api/v3/wanted/missing"))
            .and(query_param("includeSeries", "true"))
            .and(header("X-Api-Key", "k"))
            .respond_with(ResponseTemplate::new(200).set_body_json(serde_json::json!({
                "page": 1, "pageSize": 2, "totalRecords": 7,
                "records": [
                    {"id": 10, "seriesId": 3, "seasonNumber": 1, "episodeNumber": 2, "title": "Pilot", "airDateUtc": "2020-01-01T00:00:00Z", "monitored": true, "series": {"monitored": true}},
                    {"id": 11, "seriesId": 3, "seasonNumber": 1, "episodeNumber": 3, "title": "Two", "monitored": true, "series": {"monitored": false}}
                ]
            })))
            .mount(&server)
            .await;
        let c = ArrClient::new(Kind::Sonarr, &server.uri(), "k", opts()).unwrap();
        let page = c
            .wanted_page(Wanted::Missing, 1, 2, RadarrRelease::Physical)
            .await
            .unwrap();
        assert_eq!(page.total_records, 7);
        assert_eq!(page.records.len(), 2);
        assert_eq!(page.records[0].title, "S01E02 Pilot");
        assert_eq!(page.records[0].release_unix, Some(1_577_836_800));
        assert!(page.records[0].monitored);
        assert!(
            !page.records[1].monitored,
            "unmonitored series must taint the episode"
        );
    }

    #[tokio::test]
    async fn radarr_release_type_selects_the_date() {
        let server = MockServer::start().await;
        Mock::given(method("GET"))
            .and(path("/api/v3/wanted/cutoff"))
            .respond_with(ResponseTemplate::new(200).set_body_json(serde_json::json!({
                "page": 1, "pageSize": 10, "totalRecords": 1,
                "records": [{"id": 5, "title": "Film", "year": 2021, "monitored": true,
                              "physicalRelease": "2021-06-01T00:00:00Z", "digitalRelease": "2021-05-01T00:00:00Z"}]
            })))
            .mount(&server)
            .await;
        let c = ArrClient::new(Kind::Radarr, &server.uri(), "k", opts()).unwrap();
        let phys = c
            .wanted_page(Wanted::Cutoff, 1, 10, RadarrRelease::Physical)
            .await
            .unwrap();
        let digi = c
            .wanted_page(Wanted::Cutoff, 1, 10, RadarrRelease::Digital)
            .await
            .unwrap();
        let cine = c
            .wanted_page(Wanted::Cutoff, 1, 10, RadarrRelease::Cinema)
            .await
            .unwrap();
        assert_eq!(phys.records[0].title, "Film (2021)");
        assert!(phys.records[0].release_unix > digi.records[0].release_unix);
        assert_eq!(
            cine.records[0].release_unix, None,
            "missing date stays unknown"
        );
    }

    #[tokio::test]
    async fn lidarr_uses_v1_prefix_and_artist_grouping() {
        let server = MockServer::start().await;
        Mock::given(method("GET"))
            .and(path("/api/v1/wanted/missing"))
            .and(query_param("includeArtist", "true"))
            .respond_with(ResponseTemplate::new(200).set_body_json(serde_json::json!({
                "page": 1, "pageSize": 10, "totalRecords": 1,
                "records": [{"id": 8, "title": "Album", "monitored": true, "artistId": 2, "artist": {"monitored": true}}]
            })))
            .mount(&server)
            .await;
        let c = ArrClient::new(Kind::Lidarr, &server.uri(), "k", opts()).unwrap();
        let page = c
            .wanted_page(Wanted::Missing, 1, 10, RadarrRelease::Physical)
            .await
            .unwrap();
        assert_eq!(page.records[0].group, 2);
    }

    #[tokio::test]
    async fn search_posts_the_right_command_per_kind() {
        let server = MockServer::start().await;
        Mock::given(method("POST"))
            .and(path("/api/v3/command"))
            .and(body_partial_json(
                serde_json::json!({"name": "SeasonSearch", "seriesId": 3, "seasonNumber": 2}),
            ))
            .respond_with(ResponseTemplate::new(201).set_body_json(
                serde_json::json!({"id": 42, "name": "SeasonSearch", "status": "queued"}),
            ))
            .mount(&server)
            .await;
        Mock::given(method("POST"))
            .and(path("/api/v1/command"))
            .and(body_partial_json(
                serde_json::json!({"name": "BookSearch", "bookIds": [1, 2]}),
            ))
            .respond_with(
                ResponseTemplate::new(201)
                    .set_body_json(serde_json::json!({"id": 7, "status": "started"})),
            )
            .mount(&server)
            .await;
        let sonarr = ArrClient::new(Kind::Sonarr, &server.uri(), "k", opts()).unwrap();
        let st = sonarr
            .search(&Target::Season {
                series_id: 3,
                season: 2,
                items: vec![1],
            })
            .await
            .unwrap();
        assert_eq!(st.id, 42);
        assert!(!st.is_terminal());
        let readarr = ArrClient::new(Kind::Readarr, &server.uri(), "k", opts()).unwrap();
        let st = readarr
            .search(&Target::Items { items: vec![1, 2] })
            .await
            .unwrap();
        assert_eq!(st.id, 7);
    }

    #[tokio::test]
    async fn retries_on_503_then_succeeds_and_gives_up_on_401() {
        let server = MockServer::start().await;
        Mock::given(method("GET"))
            .and(path("/api/v3/system/status"))
            .respond_with(ResponseTemplate::new(503))
            .up_to_n_times(2)
            .mount(&server)
            .await;
        Mock::given(method("GET"))
            .and(path("/api/v3/system/status"))
            .respond_with(
                ResponseTemplate::new(200)
                    .set_body_json(serde_json::json!({"appName": "Sonarr", "version": "4.0.0"})),
            )
            .mount(&server)
            .await;
        Mock::given(method("GET"))
            .and(path("/api/v3/queue"))
            .respond_with(ResponseTemplate::new(401).set_body_string("nope"))
            .expect(1)
            .mount(&server)
            .await;
        let c = ArrClient::new(Kind::Sonarr, &server.uri(), "k", opts()).unwrap();
        let st = c.system_status().await.unwrap();
        assert_eq!(st.version, "4.0.0");
        let err = c.queue_total().await.unwrap_err();
        assert!(
            matches!(err, Error::Status { status: 401, .. }),
            "401 must not retry: {err}"
        );
    }

    #[tokio::test]
    async fn gives_up_after_bounded_attempts() {
        let server = MockServer::start().await;
        Mock::given(method("GET"))
            .and(path("/api/v3/queue"))
            .respond_with(ResponseTemplate::new(500))
            .expect(3)
            .mount(&server)
            .await;
        let c = ArrClient::new(Kind::Radarr, &server.uri(), "k", opts()).unwrap();
        assert!(matches!(
            c.queue_total().await.unwrap_err(),
            Error::Status { status: 500, .. }
        ));
    }

    #[test]
    fn boundary_invalid_base_url() {
        assert!(matches!(
            ArrClient::new(Kind::Sonarr, "not a url", "k", opts()),
            Err(Error::BaseUrl(_))
        ));
    }

    #[test]
    fn user_agent_accepts_obs_text_and_ascii_default() {
        let mut custom = opts();
        custom.user_agent = "Foo/1 café".to_owned();
        assert!(ArrClient::new(Kind::Sonarr, "http://localhost", "k", custom).is_ok());

        assert!(ArrClient::new(Kind::Sonarr, "http://localhost", "k", Options::default()).is_ok());
    }

    #[test]
    fn user_agent_control_character_boundaries() {
        // HTAB is the only control character a header value may hold; SP and ~ are the edges of
        // the visible range, 0x1f and DEL the first bytes outside it.
        for (value, valid) in [
            ("Foo/1\tbar", true),
            ("Foo/1 bar", true),
            ("Foo/1~", true),
            ("Foo/1\n", false),
            ("Foo/1\u{1f}", false),
            ("Foo/1\u{7f}", false),
        ] {
            let mut custom = opts();
            custom.user_agent = value.to_owned();
            let built = ArrClient::new(Kind::Sonarr, "http://localhost", "k", custom);
            if valid {
                assert!(built.is_ok(), "{value:?} must be accepted");
            } else {
                assert!(
                    matches!(built, Err(Error::UserAgent(_))),
                    "{value:?} must be refused"
                );
            }
        }
    }

    #[tokio::test]
    async fn busy_ids_merge_queue_and_recent_grabs() {
        let server = MockServer::start().await;
        Mock::given(method("GET"))
            .and(path("/api/v3/queue"))
            .respond_with(ResponseTemplate::new(200).set_body_json(serde_json::json!({
                "page": 1, "pageSize": 500, "totalRecords": 2,
                "records": [{"id": 1, "episodeId": 7}, {"id": 2, "episodeId": 5}]
            })))
            .mount(&server)
            .await;
        Mock::given(method("GET"))
            .and(path("/api/v3/history/since"))
            .respond_with(ResponseTemplate::new(200).set_body_json(serde_json::json!([
                {"id": 10, "episodeId": 9, "eventType": "grabbed"},
                {"id": 11, "episodeId": 5, "eventType": "grabbed"}
            ])))
            .mount(&server)
            .await;
        let c = ArrClient::new(Kind::Sonarr, &server.uri(), "k", Options::default()).unwrap();
        assert_eq!(c.busy_ids(24).await.unwrap(), vec![5, 7, 9]);
        assert_eq!(
            c.busy_ids(0).await.unwrap(),
            vec![5, 7],
            "0 hours skips history"
        );
    }

    /// Removes the empty certificate directory when the test ends.
    #[cfg(target_os = "linux")]
    struct DirGuard(std::path::PathBuf);

    #[cfg(target_os = "linux")]
    impl Drop for DirGuard {
        fn drop(&mut self) {
            let _ = std::fs::remove_dir_all(&self.0);
        }
    }

    /// Waits at most 100 polls of 100ms (10s) for the child, kills it on timeout, and
    /// returns whether it exited on its own with its output.
    #[cfg(target_os = "linux")]
    fn wait_bounded(mut child: std::process::Child) -> (bool, std::process::Output) {
        let mut exited = false;
        for _ in 0..100 {
            if child.try_wait().expect("try_wait failed").is_some() {
                exited = true;
                break;
            }
            std::thread::sleep(Duration::from_millis(100));
        }
        if !exited {
            let _ = child.kill();
        }
        let output = child.wait_with_output().expect("wait_with_output failed");
        (exited, output)
    }

    #[cfg(target_os = "linux")]
    #[test]
    fn empty_system_store_client_construction() {
        let temp_dir = std::env::temp_dir().join(format!(
            "snatcharr-empty-store-{}-{}",
            std::process::id(),
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .unwrap_or_default()
                .as_nanos()
        ));
        std::fs::create_dir_all(&temp_dir).expect("failed to create empty cert dir");
        let _guard = DirGuard(temp_dir.clone());
        let child_ran = temp_dir.join("child-ran");

        let exe = std::env::current_exe().expect("failed to get current_exe");
        let child = std::process::Command::new(exe)
            .args([
                "--exact",
                "tests::child_empty_system_store",
                "--ignored",
                "--nocapture",
            ])
            .env("SSL_CERT_DIR", &temp_dir)
            .env("SSL_CERT_FILE", temp_dir.join("missing-ca.pem"))
            .env("SNATCHARR_EMPTY_STORE_CHILD", &child_ran)
            .stdout(std::process::Stdio::piped())
            .stderr(std::process::Stdio::piped())
            .spawn()
            .expect("failed to spawn child test process");
        let (exited, output) = wait_bounded(child);

        let stdout = String::from_utf8_lossy(&output.stdout);
        let stderr = String::from_utf8_lossy(&output.stderr);
        assert!(
            exited,
            "child test timed out after 10s:\nstdout:\n{stdout}\nstderr:\n{stderr}"
        );
        assert!(
            output.status.success(),
            "child test failed with exit code {:?}:\nstdout:\n{stdout}\nstderr:\n{stderr}",
            output.status.code()
        );
        // A wrong test name or marker makes the child run nothing and still exit 0.
        assert!(
            child_ran.exists(),
            "child test did not run its assertions:\nstdout:\n{stdout}\nstderr:\n{stderr}"
        );
    }

    #[cfg(target_os = "linux")]
    #[tokio::test]
    #[ignore = "re-exec child test under empty store"]
    async fn child_empty_system_store() {
        // The parent names the file this child writes once its assertions pass.
        let Some(child_ran) = std::env::var_os("SNATCHARR_EMPTY_STORE_CHILD") else {
            return;
        };

        let opts = Options {
            timeout: Duration::from_millis(500),
            attempts: 1,
            backoff: Duration::from_millis(1),
            ..Options::default()
        };

        // Assert client builds Ok under empty system store.
        let client = ArrClient::new(Kind::Sonarr, "https://127.0.0.1:1", "test-key", opts);
        assert!(client.is_ok(), "ArrClient::new failed: {client:?}");
        let client = client.unwrap();

        // Assert a request to an https URL gets past client construction.
        let res = client.system_status().await;
        let err = res.expect_err("request to 127.0.0.1:1 should fail at transport");
        assert!(
            matches!(err, Error::Transport(_)),
            "expected transport error, got: {err:?}"
        );
        let msg = err.to_string();
        assert!(
            !msg.contains("No CA certificates were loaded from the system"),
            "error should not be empty CA cert store: {msg}"
        );
        assert!(
            !msg.contains("builder error"),
            "error should not be client builder error: {msg}"
        );
        std::fs::write(child_ran, "ok").expect("write child sentinel");
    }

    type TestResult = Result<(), serde_json::Error>;

    #[test]
    fn since_uses_utc_whole_seconds_and_falls_back_at_range_boundary() {
        use time::format_description::well_known::Rfc3339;

        // Positive: year rollover and leap day. Boundary: zero and an unrepresentable shift.
        for (name, input, hours, expected) in [
            (
                "year rollover",
                "2026-01-01T00:30:15.999Z",
                1,
                "2025-12-31T23:30:15Z",
            ),
            (
                "leap day",
                "2024-03-01T00:00:00Z",
                24,
                "2024-02-29T00:00:00Z",
            ),
            (
                "zero hours truncates fractions",
                "2026-01-01T00:30:15.999Z",
                0,
                "2026-01-01T00:30:15Z",
            ),
            (
                "unrepresentable shift falls back",
                "2026-01-01T00:30:15.999Z",
                u32::MAX,
                "2026-01-01T00:30:15Z",
            ),
        ] {
            let now = OffsetDateTime::parse(input, &Rfc3339).expect(name);
            let actual = since_rfc3339(now, hours);
            assert_eq!(actual, expected, "{name}");
            assert!(
                !actual.contains('.') && !actual.contains('+'),
                "{name}: UTC whole seconds only"
            );
        }
    }

    #[test]
    fn movie_rfc3339_dates_decode_with_offsets_and_missing_fields() -> TestResult {
        // Positive: UTC, offset, and .NET's seven fraction digits. Boundary: time range,
        // leap day, absent, and null. A missing `physicalRelease` catches a lost serde default.
        for (name, date, expected) in [
            ("utc", Some("2020-01-02T03:04:05Z"), Some(1_577_934_245)),
            (
                "offset",
                Some("2020-01-02T05:04:05+02:00"),
                Some(1_577_934_245),
            ),
            (
                "seven fraction digits",
                Some("2020-01-02T03:04:05.1234567Z"),
                Some(1_577_934_245),
            ),
            (
                "minimum year",
                Some("0001-01-01T00:00:00Z"),
                Some(-62_135_596_800),
            ),
            (
                "maximum year",
                Some("9999-12-31T23:59:59Z"),
                Some(253_402_300_799),
            ),
            (
                "leap day",
                Some("2024-02-29T00:00:00Z"),
                Some(1_709_164_800),
            ),
            ("null", None, None),
        ] {
            let movie: MovieLike = serde_json::from_value(serde_json::json!({
                "id": 1, "physicalRelease": date
            }))?;
            assert_eq!(
                movie_candidate(movie, RadarrRelease::Physical).release_unix,
                expected,
                "{name}"
            );
        }
        let missing: MovieLike = serde_json::from_value(serde_json::json!({"id": 1}))?;
        assert_eq!(
            movie_candidate(missing, RadarrRelease::Physical).release_unix,
            None,
            "absent date"
        );
        Ok(())
    }

    #[test]
    fn movie_rfc3339_dates_reject_invalid_text() {
        // Negative: date only, missing offset, non-date text, and an impossible day.
        for (name, date) in [
            ("date only", "2020-01-02"),
            ("no offset", "2020-01-02T03:04:05"),
            ("non-date", "not a date"),
            ("impossible day", "2021-02-29T00:00:00Z"),
        ] {
            let value = serde_json::json!({"id": 1, "physicalRelease": date});
            assert!(
                serde_json::from_value::<MovieLike>(value).is_err(),
                "{name}"
            );
        }
    }

    #[test]
    fn date_only_decodes_valid_days_and_boundary_parts() -> TestResult {
        for (name, value, expected) in [
            ("text", serde_json::json!("2020-01-02"), Some(1_577_923_200)),
            (
                "leap text",
                serde_json::json!("2024-02-29"),
                Some(1_709_164_800),
            ),
            (
                "leap parts",
                serde_json::json!({"year": 2024, "month": 2, "day": 29}),
                Some(1_709_164_800),
            ),
            (
                "maximum year",
                serde_json::json!({"year": 9999, "month": 12, "day": 31}),
                Some(253_402_214_400),
            ),
            (
                "outside range",
                serde_json::json!({"year": 10000, "month": 1, "day": 1}),
                None,
            ),
            (
                "zero month",
                serde_json::json!({"year": 2024, "month": 0, "day": 1}),
                None,
            ),
            (
                "month 13",
                serde_json::json!({"year": 2024, "month": 13, "day": 1}),
                None,
            ),
            (
                "zero day",
                serde_json::json!({"year": 2024, "month": 1, "day": 0}),
                None,
            ),
            (
                "large month",
                serde_json::json!({"year": 2024, "month": 4294967295u32, "day": 1}),
                None,
            ),
        ] {
            let date: DateOnly = serde_json::from_value(value)?;
            assert_eq!(date.unix(), expected, "{name}");
        }
        Ok(())
    }

    #[test]
    fn date_only_rejects_invalid_text() {
        // Negative: text must be a real day in the exact YYYY-MM-DD shape.
        for (name, text) in [
            ("impossible day", "2021-02-29"),
            ("unpadded day", "2020-1-2"),
            ("timestamp", "2020-01-02T00:00:00Z"),
        ] {
            assert!(
                serde_json::from_value::<DateOnly>(serde_json::json!(text)).is_err(),
                "{name}"
            );
        }
    }

    #[test]
    fn candidates_carry_the_parent_tags_and_profiles() -> TestResult {
        let episode: EpisodeLike =
            serde_json::from_value(serde_json::json!({"id": 1, "seriesId": 2,
            "seasonNumber": 1, "episodeNumber": 1,
            "series": {"monitored": true, "tags": [3, 1, 3], "qualityProfileId": 7}}))?;
        let c = episode_candidate(episode);
        assert_eq!((c.tags, c.profiles), (vec![1, 3], vec![7]));

        let movie: MovieLike = serde_json::from_value(
            serde_json::json!({"id": 1, "tags": [5], "qualityProfileId": 2}),
        )?;
        let c = movie_candidate(movie, RadarrRelease::Physical);
        assert_eq!((c.tags, c.profiles), (vec![5], vec![2]));

        let album: ChildLike = serde_json::from_value(serde_json::json!({"id": 1, "artistId": 2,
            "artist": {"monitored": true, "tags": [4], "qualityProfileId": 6}}))?;
        let c = child_candidate(album);
        assert_eq!((c.tags, c.profiles), (vec![4], vec![6]));
        Ok(())
    }

    // Chaptarr: the general and the per-format tags and profiles of the author, as one set each.
    #[test]
    fn a_chaptarr_author_contributes_every_format() -> TestResult {
        let book: ChildLike = serde_json::from_value(serde_json::json!({"id": 1, "authorId": 2,
            "author": {"monitored": true, "tags": [1], "qualityProfileId": 1,
                "audiobookTags": [2, 1], "ebookTags": [3],
                "audiobookQualityProfileId": 4, "ebookQualityProfileId": 1}}))?;
        let c = child_candidate(book);
        assert_eq!((c.tags, c.profiles), (vec![1, 2, 3], vec![1, 4]));
        Ok(())
    }

    // Boundary: a record without a parent or labels yields empty sets, so include rules drop it.
    #[test]
    fn a_record_without_labels_has_empty_sets() -> TestResult {
        let episode: EpisodeLike =
            serde_json::from_value(serde_json::json!({"id": 1, "seriesId": 2,
            "seasonNumber": 1, "episodeNumber": 1}))?;
        let c = episode_candidate(episode);
        assert!(c.tags.is_empty() && c.profiles.is_empty());
        let book: ChildLike = serde_json::from_value(serde_json::json!({"id": 1}))?;
        let c = child_candidate(book);
        assert!(c.tags.is_empty() && c.profiles.is_empty());
        Ok(())
    }

    // Whisparr v2 sends a scene without an episode number and with the day of its release, as
    // `"2020-01-02"`; its spec documents that day as an object.
    #[test]
    fn a_whisparr_scene_decodes_without_an_episode_number() -> TestResult {
        let day = 1_577_923_200; // 2020-01-02T00:00:00Z
        for release in [
            serde_json::json!("2020-01-02"),
            serde_json::json!({"year": 2020, "month": 1, "day": 2, "dayOfWeek": "thursday"}),
        ] {
            let scene: SceneLike = serde_json::from_value(serde_json::json!({"id": 1,
                "seriesId": 2, "seasonNumber": 2020, "title": "A scene", "releaseDate": release,
                "monitored": true, "series": {"monitored": true, "tags": [3], "qualityProfileId": 7}}))?;
            let c = scene_candidate(scene);
            assert_eq!(
                (c.group, c.season, c.title.as_str()),
                (2, Some(2020), "A scene")
            );
            assert_eq!(c.release_unix, Some(day));
            assert!(c.monitored);
            assert_eq!((c.tags, c.profiles), (vec![3], vec![7]));
        }
        Ok(())
    }

    // Boundary: no release day, or a day that does not exist, leaves the release time unknown.
    #[test]
    fn a_whisparr_scene_without_a_valid_day_has_no_release_time() -> TestResult {
        for release in [
            serde_json::Value::Null,
            serde_json::json!({"year": 2021, "month": 2, "day": 30}),
        ] {
            let scene: SceneLike = serde_json::from_value(serde_json::json!({"id": 1,
                "seriesId": 2, "seasonNumber": 1, "releaseDate": release}))?;
            assert_eq!(scene_candidate(scene).release_unix, None);
        }
        Ok(())
    }

    // Negative: a Sonarr episode still needs its episode number; a scene is no episode.
    #[test]
    fn an_episode_without_a_number_does_not_decode() {
        let scene = serde_json::json!({"id": 1, "seriesId": 2, "seasonNumber": 1});
        assert!(serde_json::from_value::<EpisodeLike>(scene).is_err());
    }

    // Radarr's minimum availability (#350): `isAvailable` true and false are read, a record
    // without it stays unknown, and a Whisparr v3 movie never carries it.
    #[test]
    fn a_radarr_movie_carries_its_availability() -> TestResult {
        let read = |extra: serde_json::Value| -> Result<Option<bool>, serde_json::Error> {
            let mut movie = serde_json::json!({"id": 4, "title": "A movie", "monitored": true});
            if let (Some(m), Some(e)) = (movie.as_object_mut(), extra.as_object()) {
                m.extend(e.clone());
            }
            let m: MovieLike = serde_json::from_value(movie)?;
            Ok(movie_candidate(m, RadarrRelease::Physical).available)
        };
        assert_eq!(read(serde_json::json!({"isAvailable": true}))?, Some(true));
        assert_eq!(
            read(serde_json::json!({"isAvailable": false}))?,
            Some(false)
        );
        assert_eq!(read(serde_json::json!({}))?, None);
        let w: WhisparrMovieLike = serde_json::from_value(
            serde_json::json!({"id": 4, "monitored": true, "isAvailable": false}),
        )?;
        assert_eq!(whisparr_movie_candidate(w).available, None);
        Ok(())
    }

    // Whisparr v3 has one release date, whichever date Radarr's setting would pick.
    #[test]
    fn a_whisparr_movie_uses_its_single_release_date() -> TestResult {
        let movie: WhisparrMovieLike = serde_json::from_value(serde_json::json!({"id": 4,
            "title": "A movie", "year": 2020, "monitored": true,
            "releaseDate": "2020-01-02T03:04:05Z", "inCinemas": "1999-01-01T00:00:00Z",
            "tags": [2], "qualityProfileId": 1}))?;
        let c = whisparr_movie_candidate(movie);
        assert_eq!(c.title, "A movie (2020)");
        assert_eq!(c.release_unix, Some(1_577_934_245));
        assert_eq!((c.tags, c.profiles), (vec![2], vec![1]));
        Ok(())
    }

    #[test]
    fn app_label_maps_all_kinds() {
        assert_eq!(Kind::Sonarr.app_label(), "sonarr");
        assert_eq!(Kind::Radarr.app_label(), "radarr");
        assert_eq!(Kind::Lidarr.app_label(), "lidarr");
        assert_eq!(Kind::Readarr.app_label(), "readarr");
        assert_eq!(Kind::WhisparrV2.app_label(), "whisparr_v2");
        assert_eq!(Kind::WhisparrV3.app_label(), "whisparr_v3");
    }

    #[test]
    fn error_class_maps_all_classes() {
        let e_404 = Error::Status {
            method: "GET",
            path: "test".to_owned(),
            status: 404,
            body: String::new(),
        };
        assert_eq!(e_404.error_class(), "status_4xx");

        let e_500 = Error::Status {
            method: "POST",
            path: "test".to_owned(),
            status: 503,
            body: String::new(),
        };
        assert_eq!(e_500.error_class(), "status_5xx");

        let decode_err: Result<serde_json::Value, _> = serde_json::from_str("invalid json");
        let e_decode = Error::Decode {
            path: "test".to_owned(),
            source: decode_err.unwrap_err(),
        };
        assert_eq!(e_decode.error_class(), "decode");

        let url_err = Url::parse("invalid-url").unwrap_err();
        let e_base = Error::BaseUrl(url_err);
        assert_eq!(e_base.error_class(), "connect");

        let e_kind = Error::UnsupportedKind(Kind::Radarr);
        assert_eq!(e_kind.error_class(), "connect");
    }

    /// Verifies `season_totals` decodes valid seasons and skips malformed, special, or
    /// out-of-range season entries.
    #[tokio::test]
    async fn season_totals_keeps_valid_regular_seasons_and_skips_invalid_entries() {
        let server = MockServer::start().await;
        Mock::given(method("GET"))
            .and(path("/api/v3/series/42"))
            .respond_with(ResponseTemplate::new(200).set_body_json(serde_json::json!({
                "seasons": [
                    {"seasonNumber": 0, "statistics": {"totalEpisodeCount": 5}},
                    {"seasonNumber": 1, "statistics": {"totalEpisodeCount": 10}},
                    {"seasonNumber": 2, "statistics": {"totalEpisodeCount": 8}},
                    {"statistics": {"totalEpisodeCount": 12}},
                    {"seasonNumber": 3, "statistics": null},
                    {"seasonNumber": 4, "statistics": {"totalEpisodeCount": 0}},
                    {"seasonNumber": 5, "statistics": {"totalEpisodeCount": -3}},
                    {"seasonNumber": 6, "statistics": {"totalEpisodeCount": i64::from(u32::MAX) + 1}}
                ]
            })))
            .mount(&server)
            .await;
        let client = ArrClient::new(Kind::Sonarr, &server.uri(), "k", opts()).unwrap();
        let totals = client.season_totals(42).await.unwrap();
        assert_eq!(totals, BTreeMap::from([(1, 10), (2, 8)]));
    }

    /// Verifies `season_totals` treats a null or missing `seasons` field as an empty map.
    #[tokio::test]
    async fn season_totals_accepts_null_and_missing_seasons() {
        let server = MockServer::start().await;
        Mock::given(method("GET"))
            .and(path("/api/v3/series/1"))
            .respond_with(ResponseTemplate::new(200).set_body_json(serde_json::json!({
                "seasons": null
            })))
            .mount(&server)
            .await;
        Mock::given(method("GET"))
            .and(path("/api/v3/series/2"))
            .respond_with(ResponseTemplate::new(200).set_body_json(serde_json::json!({})))
            .mount(&server)
            .await;
        let client = ArrClient::new(Kind::WhisparrV2, &server.uri(), "k", opts()).unwrap();
        assert!(client.season_totals(1).await.unwrap().is_empty());
        assert!(client.season_totals(2).await.unwrap().is_empty());
    }

    /// Verifies `season_totals` surfaces HTTP 404 and rejects non-Sonarr kinds without sending
    /// an HTTP request.
    #[tokio::test]
    async fn season_totals_fails_on_404_and_rejects_unsupported_kind_without_request() {
        let server = MockServer::start().await;
        let radarr = ArrClient::new(Kind::Radarr, &server.uri(), "k", opts()).unwrap();
        let err = radarr.season_totals(7).await.unwrap_err();
        assert!(
            err.to_string().contains("radarr"),
            "error must name the unsupported kind: {err}"
        );
        assert!(
            server.received_requests().await.unwrap().is_empty(),
            "unsupported kind must not send any HTTP request"
        );

        Mock::given(method("GET"))
            .and(path("/api/v3/series/99"))
            .respond_with(ResponseTemplate::new(404).set_body_string("Not Found"))
            .mount(&server)
            .await;
        let sonarr = ArrClient::new(Kind::Sonarr, &server.uri(), "k", opts()).unwrap();
        assert!(matches!(
            sonarr.season_totals(99).await,
            Err(Error::Status { status: 404, .. })
        ));
    }

    type RecordedCall = (Kind, &'static str, Duration, Option<String>);

    #[derive(Debug, Default)]
    struct TestObserver {
        calls: std::sync::Mutex<Vec<RecordedCall>>,
    }

    impl RequestObserver for TestObserver {
        fn on_request(
            &self,
            app: Kind,
            operation: &'static str,
            duration: Duration,
            error: Option<&Error>,
        ) {
            self.calls.lock().unwrap().push((
                app,
                operation,
                duration,
                error.map(|e| e.error_class().to_owned()),
            ));
        }
    }

    #[tokio::test]
    async fn observer_notified_on_success_and_error() {
        let server = MockServer::start().await;
        Mock::given(method("GET"))
            .and(path("/api/v3/system/status"))
            .respond_with(ResponseTemplate::new(200).set_body_json(serde_json::json!({
                "appName": "Sonarr",
                "version": "4.0.0"
            })))
            .mount(&server)
            .await;

        Mock::given(method("GET"))
            .and(path("/api/v3/queue"))
            .respond_with(ResponseTemplate::new(500).set_body_string("Internal Error"))
            .mount(&server)
            .await;

        let observer = Arc::new(TestObserver::default());
        let mut client_opts = opts();
        client_opts.attempts = 1;
        client_opts.observer = Some(observer.clone());

        let client = ArrClient::new(Kind::Sonarr, &server.uri(), "k", client_opts).unwrap();

        // 1. Success call
        let status = client.system_status().await.unwrap();
        assert_eq!(status.app_name, "Sonarr");

        // 2. Error call
        let queue_res = client.queue_total().await;
        assert!(queue_res.is_err());

        let calls = observer.calls.lock().unwrap().clone();
        assert_eq!(calls.len(), 2);

        // First call: system_status, success
        assert_eq!(calls[0].0, Kind::Sonarr);
        assert_eq!(calls[0].1, "system_status");
        assert_eq!(calls[0].3, None);

        // Second call: queue, status_5xx
        assert_eq!(calls[1].0, Kind::Sonarr);
        assert_eq!(calls[1].1, "queue");
        assert_eq!(calls[1].3, Some("status_5xx".to_owned()));
    }
}
