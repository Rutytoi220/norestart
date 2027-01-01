//! Zero-dependency drop-in `norestart` SSE client for any Rust app.
//! Supports Unix domain sockets (`NORESTART_SOCKET`) under `#[cfg(unix)]` with TCP loopback
//! fallback (`NORESTART_URL`), Bearer auth, `Last-Event-ID` reconnect replay, exponential backoff,
//! and standardized v1 ACK reporting.

use std::env;
use std::io::{BufRead, BufReader, Read, Write};
use std::net::TcpStream;
use std::path::Path;
use std::thread;
use std::time::Duration;

#[cfg(unix)]
use std::os::unix::net::UnixStream;

fn build_request(host_header: &str, app: &str, token: &str, last_event_id: u64) -> String {
    let auth_header = if token.is_empty() {
        String::new()
    } else {
        format!("Authorization: Bearer {token}\r\n")
    };
    let last_id_header = if last_event_id > 0 {
        format!("Last-Event-ID: {last_event_id}\r\n")
    } else {
        String::new()
    };
    format!(
        "GET /events?app={app} HTTP/1.1\r\nHost: {host_header}\r\nAccept: text/event-stream\r\n{auth_header}{last_id_header}Connection: keep-alive\r\n\r\n"
    )
}

fn build_ack_request(host_header: &str, app: &str, token: &str, status: &str, message: &str) -> String {
    let applied = status == "ok";
    let body = format!(
        r#"{{"app":"{}","applied":{},"status":"{}","message":"{}"}}"#,
        json_escape(app),
        applied,
        json_escape(status),
        json_escape(message)
    );
    let auth_header = if token.is_empty() {
        String::new()
    } else {
        format!("Authorization: Bearer {token}\r\n")
    };
    format!(
        "POST /ack HTTP/1.1\r\nHost: {host_header}\r\nContent-Type: application/json\r\nContent-Length: {}\r\n{auth_header}Connection: close\r\n\r\n{}",
        body.len(),
        body
    )
}

fn json_escape(s: &str) -> String {
    s.replace('\\', "\\\\")
        .replace('"', "\\\"")
        .replace('\r', "")
        .replace('\n', "")
}

fn parse_sse_id_line(line: &str) -> Option<u64> {
    line.strip_prefix("id: ")?.trim().parse::<u64>().ok()
}

fn parse_sse_data_line(line: &str) -> Option<&str> {
    line.strip_prefix("data: ")
}

fn normalize_host_port(url: &str) -> String {
    url.trim_start_matches("http://")
        .trim_start_matches("https://")
        .trim_end_matches('/')
        .to_string()
}

enum Transport {
    Tcp(TcpStream),
    #[cfg(unix)]
    Unix(UnixStream),
}

impl Read for Transport {
    fn read(&mut self, buf: &mut [u8]) -> std::io::Result<usize> {
        match self {
            Transport::Tcp(s) => s.read(buf),
            #[cfg(unix)]
            Transport::Unix(s) => s.read(buf),
        }
    }
}

impl Write for Transport {
    fn write(&mut self, buf: &[u8]) -> std::io::Result<usize> {
        match self {
            Transport::Tcp(s) => s.write(buf),
            #[cfg(unix)]
            Transport::Unix(s) => s.write(buf),
        }
    }

    fn flush(&mut self) -> std::io::Result<()> {
        match self {
            Transport::Tcp(s) => s.flush(),
            #[cfg(unix)]
            Transport::Unix(s) => s.flush(),
        }
    }
}

impl Transport {
    fn try_clone(&self) -> std::io::Result<Self> {
        match self {
            Transport::Tcp(s) => Ok(Transport::Tcp(s.try_clone()?)),
            #[cfg(unix)]
            Transport::Unix(s) => Ok(Transport::Unix(s.try_clone()?)),
        }
    }
}

fn connect_transport(socket_path: &str, host_port: &str) -> Option<(Transport, String)> {
    #[cfg(unix)]
    if !socket_path.is_empty() && Path::new(socket_path).exists() {
        if let Ok(stream) = UnixStream::connect(socket_path) {
            return Some((Transport::Unix(stream), "localhost".to_string()));
        }
    }
    let _ = socket_path;
    let stream = TcpStream::connect(host_port).ok()?;
    Some((Transport::Tcp(stream), host_port.to_string()))
}

/// Sends a single v1 ACK to the bus (best-effort).
pub fn send_ack(socket_path: &str, url: &str, app: &str, token: &str, status: &str, message: &str) {
    let host_port = normalize_host_port(url);
    if let Some((mut stream, host_header)) = connect_transport(socket_path, &host_port) {
        let req = build_ack_request(&host_header, app, token, status, message);
        let _ = stream.write_all(req.as_bytes());
        let _ = stream.flush();
    }
}

/// Spawns a background thread subscribing to the local `norestart` SSE bus.
/// Reads `NORESTART_SOCKET`, `NORESTART_URL`, and `NORESTART_TOKEN` from env.
pub fn spawn_listener<F>(app: &str, on_event: F) -> thread::JoinHandle<()>
where
    F: FnMut(&str) + Send + 'static,
{
    let socket_path = env::var("NORESTART_SOCKET").unwrap_or_default();
    let url = env::var("NORESTART_URL").unwrap_or_else(|_| "http://127.0.0.1:4747".to_string());
    let token = env::var("NORESTART_TOKEN").unwrap_or_default();
    spawn_listener_with(app, &socket_path, &url, &token, on_event)
}

/// Explicit variant of `spawn_listener` taking `socket_path`, `url`, and `token` directly.
pub fn spawn_listener_with<F>(
    app: &str,
    socket_path: &str,
    url: &str,
    token: &str,
    mut on_event: F,
) -> thread::JoinHandle<()>
where
    F: FnMut(&str) + Send + 'static,
{
    let app = app.to_string();
    let socket_path = socket_path.to_string();
    let host_port = normalize_host_port(url);
    let url = url.to_string();
    let token = token.to_string();

    thread::spawn(move || {
        let mut last_event_id: u64 = 0;
        let mut backoff = Duration::from_millis(500);
        let max_backoff = Duration::from_secs(15);

        loop {
            if let Some((mut stream, host_header)) = connect_transport(&socket_path, &host_port) {
                let req = build_request(&host_header, &app, &token, last_event_id);
                if stream.write_all(req.as_bytes()).is_ok() {
                    if let Ok(read_stream) = stream.try_clone() {
                        let reader = BufReader::new(read_stream);
                        let mut first_line = true;
                        let mut rejected = false;
                        for line in reader.lines() {
                            match line {
                                Ok(l) => {
                                    if first_line {
                                        first_line = false;
                                        if l.contains(" 204 ") || l.contains(" 401 ") || l.contains(" 403 ") {
                                            rejected = true;
                                            break;
                                        }
                                        backoff = Duration::from_millis(500);
                                        continue;
                                    }
                                    if let Some(eid) = parse_sse_id_line(&l) {
                                        if eid > last_event_id {
                                            last_event_id = eid;
                                        }
                                    } else if let Some(payload) = parse_sse_data_line(&l) {
                                        on_event(payload);
                                        send_ack(&socket_path, &url, &app, &token, "ok", "applied");
                                    }
                                }
                                Err(_) => break,
                            }
                        }
                        if rejected {
                            return;
                        }
                    }
                }
            }
            thread::sleep(backoff);
            backoff = std::cmp::min(backoff * 2, max_backoff);
        }
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::net::TcpListener;
    use std::sync::mpsc;

    #[test]
    fn builds_request_with_token_and_last_event_id() {
        let with_tok = build_request("127.0.0.1:4747", "vesktop", "secret123", 42);
        assert!(with_tok.starts_with("GET /events?app=vesktop HTTP/1.1\r\n"));
        assert!(with_tok.contains("Authorization: Bearer secret123\r\n"));
        assert!(with_tok.contains("Last-Event-ID: 42\r\n"));
        assert!(with_tok.contains("Accept: text/event-stream\r\n"));

        let no_tok = build_request("localhost", "demo", "", 0);
        assert!(!no_tok.contains("Authorization:"));
        assert!(!no_tok.contains("Last-Event-ID:"));
    }

    #[test]
    fn parses_sse_id_and_data_lines() {
        assert_eq!(parse_sse_id_line("id: 19"), Some(19));
        assert_eq!(parse_sse_id_line(": ping"), None);
        assert_eq!(parse_sse_data_line("event: change"), None);
        assert_eq!(
            parse_sse_data_line(r#"data: {"app":"demo","event":"modify"}"#),
            Some(r#"{"app":"demo","event":"modify"}"#)
        );
    }

    #[test]
    fn connects_sends_auth_header_and_receives_sse_event() {
        let listener = TcpListener::bind("127.0.0.1:0").expect("bind mock sse server");
        let addr = listener.local_addr().unwrap();
        let (hdr_tx, hdr_rx) = mpsc::channel::<String>();
        let (ev_tx, ev_rx) = mpsc::channel::<String>();

        let server = thread::spawn(move || {
            let (mut sock, _) = listener.accept().expect("accept client");
            let mut reader = BufReader::new(sock.try_clone().unwrap());
            let mut headers = String::new();
            loop {
                let mut line = String::new();
                if reader.read_line(&mut line).unwrap() == 0 || line == "\r\n" {
                    break;
                }
                headers.push_str(&line);
            }
            hdr_tx.send(headers).unwrap();
            let resp = "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n: connected\n\nid: 5\ndata: {\"app\":\"rustapp\",\"event\":\"modify\"}\n\n";
            sock.write_all(resp.as_bytes()).unwrap();
            sock.flush().unwrap();
            // Accept optional /ack connection.
            let _ = listener.accept();
        });

        let url = format!("http://{addr}");
        let _client = spawn_listener_with("rustapp", "", &url, "tok-xyz", move |payload| {
            let _ = ev_tx.send(payload.to_string());
        });

        let headers = hdr_rx.recv_timeout(Duration::from_secs(2)).expect("headers");
        assert!(headers.contains("GET /events?app=rustapp HTTP/1.1"));
        assert!(headers.contains("Authorization: Bearer tok-xyz"));

        let ev = ev_rx.recv_timeout(Duration::from_secs(2)).expect("sse event");
        assert_eq!(ev, r#"{"app":"rustapp","event":"modify"}"#);

        let _ = server.join();
    }
}
