//! Zero-dependency drop-in `norestart` SSE client for any Rust app.
//!
//! Usage:
//! ```rust
//! mod norestart;
//! norestart::spawn_listener("my-rust-app", |json_event| {
//!     println!("Reload without restart: {json_event}");
//! });
//! ```

use std::env;
use std::io::{BufRead, BufReader, Write};
use std::net::TcpStream;
use std::thread;
use std::time::Duration;

fn build_request(host_port: &str, app: &str, token: &str) -> String {
    let auth_header = if token.is_empty() {
        String::new()
    } else {
        format!("Authorization: Bearer {token}\r\n")
    };
    format!(
        "GET /events?app={app} HTTP/1.1\r\nHost: {host_port}\r\nAccept: text/event-stream\r\n{auth_header}Connection: keep-alive\r\n\r\n"
    )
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

/// Spawns a background thread that subscribes to the local `norestart` SSE bus.
/// Reads `NORESTART_URL` (default `http://127.0.0.1:4747`) and `NORESTART_TOKEN` from env.
pub fn spawn_listener<F>(app: &str, on_event: F) -> thread::JoinHandle<()>
where
    F: FnMut(&str) + Send + 'static,
{
    let url = env::var("NORESTART_URL").unwrap_or_else(|_| "http://127.0.0.1:4747".to_string());
    let token = env::var("NORESTART_TOKEN").unwrap_or_default();
    spawn_listener_with(app, &url, &token, on_event)
}

/// Explicit variant of `spawn_listener` taking `url` and `token` directly.
pub fn spawn_listener_with<F>(
    app: &str,
    url: &str,
    token: &str,
    mut on_event: F,
) -> thread::JoinHandle<()>
where
    F: FnMut(&str) + Send + 'static,
{
    let app = app.to_string();
    let host_port = normalize_host_port(url);
    let token = token.to_string();

    thread::spawn(move || loop {
        if let Ok(mut stream) = TcpStream::connect(&host_port) {
            let req = build_request(&host_port, &app, &token);
            if stream.write_all(req.as_bytes()).is_ok() {
                let reader = BufReader::new(stream);
                for line in reader.lines() {
                    match line {
                        Ok(l) => {
                            if let Some(payload) = parse_sse_data_line(&l) {
                                on_event(payload);
                            }
                        }
                        Err(_) => break,
                    }
                }
            }
        }
        thread::sleep(Duration::from_secs(2));
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::net::TcpListener;
    use std::sync::mpsc;

    #[test]
    fn builds_request_with_and_without_token() {
        let with_tok = build_request("127.0.0.1:4747", "vesktop", "secret123");
        assert!(with_tok.starts_with("GET /events?app=vesktop HTTP/1.1\r\n"));
        assert!(with_tok.contains("Authorization: Bearer secret123\r\n"));
        assert!(with_tok.contains("Accept: text/event-stream\r\n"));

        let no_tok = build_request("127.0.0.1:4747", "demo", "");
        assert!(!no_tok.contains("Authorization:"));
    }

    #[test]
    fn parses_sse_data_lines_only() {
        assert_eq!(parse_sse_data_line(": ping"), None);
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
            let resp = "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\n\r\n: connected\n\ndata: {\"app\":\"rustapp\",\"event\":\"modify\"}\n\n";
            sock.write_all(resp.as_bytes()).unwrap();
            sock.flush().unwrap();
        });

        let url = format!("http://{addr}");
        let _client = spawn_listener_with("rustapp", &url, "tok-xyz", move |payload| {
            let _ = ev_tx.send(payload.to_string());
        });

        let headers = hdr_rx.recv_timeout(Duration::from_secs(2)).expect("headers");
        assert!(headers.contains("GET /events?app=rustapp HTTP/1.1"));
        assert!(headers.contains("Authorization: Bearer tok-xyz"));

        let ev = ev_rx.recv_timeout(Duration::from_secs(2)).expect("sse event");
        assert_eq!(ev, r#"{"app":"rustapp","event":"modify"}"#);

        server.join().unwrap();
    }
}
