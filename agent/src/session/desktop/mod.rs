//! Remote desktop sessions: the screen is streamed as JPEG-encoded changed
//! regions, and the operator's pointer and keyboard are replayed here.
//!
//! Flow control is end to end: the viewer acknowledges every frame once it
//! has drawn it, and capture pauses while `MAX_IN_FLIGHT` frames are
//! unacknowledged, so a slow link lowers the frame rate instead of building
//! up latency.

pub mod capture;
pub mod encode;
pub mod input;

use std::sync::atomic::{AtomicBool, AtomicU32, Ordering};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use anyhow::Result;
use serde::{Deserialize, Serialize};
use tokio_util::sync::CancellationToken;

use self::capture::{CaptureOptions, Capturer, Display};
use self::encode::Image;
use self::input::{Injector, InputEvent, Mapping};
use super::{FrameSender, Inbound, SessionIo};

const MAX_IN_FLIGHT: u32 = 3;
/// After this long without an acknowledgement, frames are sent anyway.
const ACK_TIMEOUT: Duration = Duration::from_secs(2);
const POLL: Duration = Duration::from_millis(100);
/// Above this width, "auto" halves the resolution.
const AUTO_HALF_ABOVE: u32 = 1920;

#[derive(Clone, Copy, Debug, Default, Deserialize, Serialize, PartialEq, Eq)]
#[serde(rename_all = "lowercase")]
pub enum Scale {
    #[default]
    Auto,
    Full,
    Half,
}

#[derive(Debug, Default, Deserialize)]
#[serde(default)]
pub struct DesktopParams {
    pub display: Option<u32>,
    pub quality: Option<u8>,
    pub fps: Option<u32>,
    pub scale: Option<Scale>,
    pub view_only: bool,
}

#[derive(Clone, Debug)]
struct Settings {
    display: Option<u32>,
    quality: u8,
    fps: u32,
    scale: Scale,
}

impl Settings {
    fn half(&self, display: &Display) -> bool {
        match self.scale {
            Scale::Full => false,
            Scale::Half => true,
            Scale::Auto => display.pixel_width() > AUTO_HALF_ABOVE,
        }
    }
}

/// State shared by the session task, the capture thread and the input
/// thread.
struct Shared {
    settings: Mutex<Settings>,
    /// The capturer must be reopened (display, rate or scale changed).
    reopen: AtomicBool,
    /// The next frame must be sent whole.
    refresh: AtomicBool,
    acked: AtomicU32,
    stop: AtomicBool,
    mapping: Mutex<Option<Mapping>>,
}

#[derive(Debug, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
enum ClientMessage {
    Ack {
        seq: u32,
    },
    Refresh,
    Settings {
        quality: Option<u8>,
        fps: Option<u32>,
        scale: Option<Scale>,
        display: Option<u32>,
    },
    Pointer {
        x: f64,
        y: f64,
        #[serde(default)]
        buttons: u8,
    },
    Wheel {
        #[serde(default)]
        dx: i32,
        #[serde(default)]
        dy: i32,
    },
    Key {
        key: String,
        #[serde(default)]
        code: String,
        down: bool,
        #[serde(default)]
        repeat: bool,
    },
    Text {
        text: String,
    },
    ReleaseAll,
}

#[derive(Serialize)]
#[serde(tag = "type", rename_all = "snake_case")]
enum AgentMessage<'a> {
    /// Sent first and whenever the frame size or display changes.
    Init {
        width: u32,
        height: u32,
        display: u32,
        displays: &'a [Display],
        quality: u8,
        fps: u32,
        scale: Scale,
        view_only: bool,
    },
    /// Something the operator should know that does not end the session.
    Notice { message: &'a str },
}

pub async fn run(
    params: DesktopParams,
    io: &mut SessionIo,
    cancel: CancellationToken,
) -> Result<()> {
    let shared = Arc::new(Shared {
        settings: Mutex::new(Settings {
            display: params.display,
            quality: params.quality.unwrap_or(70).clamp(10, 95),
            fps: params.fps.unwrap_or(30).clamp(1, 60),
            scale: params.scale.unwrap_or_default(),
        }),
        reopen: AtomicBool::new(false),
        refresh: AtomicBool::new(false),
        acked: AtomicU32::new(0),
        stop: AtomicBool::new(false),
        mapping: Mutex::new(None),
    });
    let view_only = params.view_only;

    let mut capture = Some({
        let shared = shared.clone();
        let out = io.out.clone();
        tokio::task::spawn_blocking(move || capture_loop(&shared, &out, view_only))
    });

    let (input_tx, input_thread) = if view_only {
        (None, None)
    } else {
        let (tx, rx) = std::sync::mpsc::channel::<InputEvent>();
        let shared = shared.clone();
        let out = io.out.clone();
        let thread = std::thread::Builder::new()
            .name("desktop-input".into())
            .spawn(move || input_loop(rx, &shared, &out))?;
        (Some(tx), Some(thread))
    };

    let mut captured = None;
    loop {
        tokio::select! {
            _ = cancel.cancelled() => break,
            result = capture.as_mut().expect("capture runs until the loop ends") => {
                capture = None;
                captured = Some(result);
                break;
            }
            message = io.recv() => match message {
                Some(Inbound::Control(json)) => handle_message(&json, &shared, input_tx.as_ref()),
                Some(Inbound::Data(_)) => {}
                Some(Inbound::End(_)) | None => break,
            },
        }
    }

    shared.stop.store(true, Ordering::SeqCst);
    drop(input_tx);
    if let Some(thread) = input_thread {
        let _ = tokio::task::spawn_blocking(move || thread.join()).await;
    }
    let result = match (captured, capture) {
        (Some(result), _) => result,
        (None, Some(handle)) => handle.await,
        (None, None) => Ok(Ok(())),
    };
    match result {
        Ok(Ok(())) => Ok(()),
        Ok(Err(err)) => {
            let message = format!("{err:#}");
            tracing::warn!(error = %message, "screen capture failed");
            io.out.fail("unavailable", message).await;
            Ok(())
        }
        Err(err) => {
            io.out
                .fail("internal", "screen capture stopped unexpectedly")
                .await;
            Err(err.into())
        }
    }
}

fn handle_message(
    json: &str,
    shared: &Shared,
    input: Option<&std::sync::mpsc::Sender<InputEvent>>,
) {
    let message: ClientMessage = match serde_json::from_str(json) {
        Ok(message) => message,
        Err(err) => {
            tracing::debug!(error = %err, "ignoring malformed desktop message");
            return;
        }
    };
    let event = match message {
        ClientMessage::Ack { seq } => {
            shared.acked.store(seq, Ordering::SeqCst);
            return;
        }
        ClientMessage::Refresh => {
            shared.refresh.store(true, Ordering::SeqCst);
            return;
        }
        ClientMessage::Settings {
            quality,
            fps,
            scale,
            display,
        } => {
            let mut settings = shared.settings.lock().expect("settings lock");
            if let Some(quality) = quality {
                settings.quality = quality.clamp(10, 95);
                shared.refresh.store(true, Ordering::SeqCst);
            }
            let mut reopen = false;
            if let Some(fps) = fps.map(|f| f.clamp(1, 60)).filter(|f| *f != settings.fps) {
                settings.fps = fps;
                reopen = true;
            }
            if let Some(scale) = scale.filter(|s| *s != settings.scale) {
                settings.scale = scale;
                reopen = true;
            }
            if display.is_some() && display != settings.display {
                settings.display = display;
                reopen = true;
            }
            if reopen {
                shared.reopen.store(true, Ordering::SeqCst);
            }
            return;
        }
        ClientMessage::Pointer { x, y, buttons } => InputEvent::Pointer { x, y, buttons },
        ClientMessage::Wheel { dx, dy } => InputEvent::Wheel { dx, dy },
        ClientMessage::Key {
            key,
            code,
            down,
            repeat,
        } => InputEvent::Key {
            key,
            code,
            down,
            repeat,
        },
        ClientMessage::Text { text } => InputEvent::Text(text),
        ClientMessage::ReleaseAll => InputEvent::ReleaseAll,
    };
    if let Some(input) = input {
        let _ = input.send(event);
    }
}

fn input_loop(events: std::sync::mpsc::Receiver<InputEvent>, shared: &Shared, out: &FrameSender) {
    let mut injector = match Injector::new() {
        Ok(injector) => injector,
        Err(err) => {
            tracing::warn!(error = %err, "remote input unavailable");
            out.blocking_control(&AgentMessage::Notice {
                message: &format!("Remote input is unavailable: {err}"),
            });
            return;
        }
    };
    let mut reported = false;
    while let Ok(event) = events.recv() {
        let mapping = *shared.mapping.lock().expect("mapping lock");
        if let Err(err) = injector.apply(event, mapping)
            && !reported
        {
            reported = true;
            tracing::warn!(error = %err, "input injection failed");
            out.blocking_control(&AgentMessage::Notice {
                message: &format!("Input could not be delivered: {err}"),
            });
        }
    }
    // The channel closes when the session ends; the injector releases any
    // keys and buttons still held as it is dropped.
}

struct Stream {
    capturer: Box<dyn Capturer>,
    display: Display,
    displays: Vec<Display>,
    half: bool,
}

fn open_stream(shared: &Shared) -> Result<Stream> {
    let settings = shared.settings.lock().expect("settings lock").clone();
    let displays = capture::displays()?;
    let screen = settings
        .display
        .and_then(|id| displays.iter().find(|d| d.id == id))
        .or_else(|| displays.iter().find(|d| d.primary))
        .unwrap_or(&displays[0])
        .clone();
    let half = settings.half(&screen);
    let capturer = capture::open(
        &screen,
        &CaptureOptions {
            fps: settings.fps,
            logical: half,
        },
    )?;
    tracing::info!(
        display = %screen.name,
        width = screen.width,
        height = screen.height,
        scale = screen.scale,
        half,
        fps = settings.fps,
        "screen capture started"
    );
    Ok(Stream {
        half: half && !capturer.logical(),
        capturer,
        display: screen,
        displays,
    })
}

fn capture_loop(shared: &Shared, out: &FrameSender, view_only: bool) -> Result<()> {
    let mut stream: Option<Stream> = None;
    let mut previous: Option<Image> = None;
    let mut current = Image::default();
    let mut announced: Option<(u32, u32, u32)> = None;
    let mut seq: u32 = 0;
    let mut last_send = Instant::now();

    while !shared.stop.load(Ordering::SeqCst) {
        if stream.is_none() || shared.reopen.swap(false, Ordering::SeqCst) {
            // Stop the old stream before starting another on the same screen.
            drop(stream.take());
            stream = Some(open_stream(shared)?);
            previous = None;
            announced = None;
        }
        let active = stream.as_mut().expect("stream was just opened");

        let in_flight = seq.wrapping_sub(shared.acked.load(Ordering::SeqCst));
        if in_flight >= MAX_IN_FLIGHT && last_send.elapsed() < ACK_TIMEOUT {
            std::thread::sleep(Duration::from_millis(4));
            continue;
        }

        let frame = match active.capturer.next_frame(POLL)? {
            Some(frame) => frame,
            None => {
                // Some backends only deliver frames when the screen changes;
                // answer a refresh with the last image.
                if shared.refresh.swap(false, Ordering::SeqCst)
                    && let Some(last) = &previous
                {
                    seq = seq.wrapping_add(1);
                    if !send_frame(out, seq, last, &encode::full_rects(last), shared)? {
                        return Ok(());
                    }
                    last_send = Instant::now();
                }
                continue;
            }
        };
        encode::normalize(&frame, active.half, &mut current);
        active.capturer.recycle(frame);

        let shape = (current.width, current.height, active.display.id);
        if announced != Some(shape) {
            let settings = shared.settings.lock().expect("settings lock").clone();
            *shared.mapping.lock().expect("mapping lock") = Some(Mapping {
                origin_x: active.display.x,
                origin_y: active.display.y,
                scale_x: active.display.width as f64 / current.width as f64,
                scale_y: active.display.height as f64 / current.height as f64,
                frame_width: current.width,
                frame_height: current.height,
            });
            let init = AgentMessage::Init {
                width: current.width,
                height: current.height,
                display: active.display.id,
                displays: &active.displays,
                quality: settings.quality,
                fps: settings.fps,
                scale: settings.scale,
                view_only,
            };
            if !out.blocking_control(&init) {
                return Ok(());
            }
            announced = Some(shape);
            previous = None;
        }

        let rects = if shared.refresh.swap(false, Ordering::SeqCst) {
            encode::full_rects(&current)
        } else {
            encode::dirty_rects(previous.as_ref(), &current)
        };
        if !rects.is_empty() {
            seq = seq.wrapping_add(1);
            if !send_frame(out, seq, &current, &rects, shared)? {
                return Ok(());
            }
            last_send = Instant::now();
        }
        // Keep this frame for the next comparison and reuse the old buffer.
        let reuse = previous.replace(std::mem::take(&mut current));
        if let Some(reuse) = reuse {
            current = reuse;
        }
    }
    Ok(())
}

/// Encodes and sends one frame; false once the session is gone.
fn send_frame(
    out: &FrameSender,
    seq: u32,
    image: &Image,
    rects: &[encode::Rect],
    shared: &Shared,
) -> Result<bool> {
    let quality = shared.settings.lock().expect("settings lock").quality;
    let encoded = encode::encode_rects(image, rects, quality)?;
    for message in encode::pack(seq, rects, &encoded) {
        if !out.blocking_data(message) {
            return Ok(false);
        }
    }
    Ok(true)
}
