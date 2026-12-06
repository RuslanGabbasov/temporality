//! Runtime Monitor (§7.2, §10.5 п.9): фактическое поведение операции — процессы,
//! файловые операции, сетевые соединения, потребление ресурсов (best effort на macOS),
//! обнаружение выхода за разрешённые пределы.

use std::process::Stdio;
use std::time::Duration;

use protocol::execution::RuntimeObservation;
use tokio::process::Command;

#[derive(Debug, Clone)]
pub struct RuntimeMonitor {
    observation: RuntimeObservation,
    max_output_bytes: usize,
    output_budget_violated: bool,
}

impl RuntimeMonitor {
    pub fn new(max_output_bytes: usize) -> Self {
        Self {
            observation: RuntimeObservation::default(),
            max_output_bytes,
            output_budget_violated: false,
        }
    }

    pub fn record_process(&mut self, cmdline: &str) {
        self.observation.processes.push(cmdline.to_string());
    }

    pub fn record_child(&mut self, cmdline: &str) {
        self.observation.child_processes.push(cmdline.to_string());
    }

    pub fn record_file_op(&mut self, op: &str) {
        self.observation.file_operations.push(op.to_string());
    }

    pub fn record_network(&mut self, conn: &str) {
        self.observation.network_connections.push(conn.to_string());
    }

    pub fn record_violation(&mut self, violation: &str) {
        self.observation.violations.push(violation.to_string());
    }

    pub fn note_output_bytes(&mut self, total: usize) {
        if total > self.max_output_bytes && !self.output_budget_violated {
            self.output_budget_violated = true;
            self.record_violation("output_limit_exceeded");
        }
    }

    pub fn note_timeout(&mut self) {
        self.record_violation("timeout_exceeded");
    }

    /// Best-effort съём потребления ресурсов процесса (`ps`); сбой не прерывает исполнение.
    pub async fn sample_resources(&mut self, pid: u32) {
        if let Some((rss, cpu)) = sample_process_resources(pid).await {
            self.observation.peak_memory_bytes = Some(rss);
            self.observation.cpu_seconds = Some(cpu);
        }
    }

    pub fn into_observation(self) -> RuntimeObservation {
        self.observation
    }
}

/// Потребление процесса: RSS (байты) и CPU (секунды), best effort через `ps`.
pub async fn sample_process_resources(pid: u32) -> Option<(u64, f64)> {
    let output = tokio::time::timeout(
        Duration::from_secs(2),
        Command::new("ps")
            .args(["-o", "rss=,cputime=", "-p", &pid.to_string()])
            .stdout(Stdio::piped())
            .stderr(Stdio::null())
            .kill_on_drop(true)
            .output(),
    )
    .await
    .ok()?
    .ok()?;
    let line = String::from_utf8_lossy(&output.stdout);
    let mut parts = line.split_whitespace();
    let rss_kb: u64 = parts.next()?.parse().ok()?;
    let cpu = parse_cputime(parts.next().unwrap_or("0:00.00"));
    Some((rss_kb * 1024, cpu))
}

fn parse_cputime(value: &str) -> f64 {
    // Формат `ps`: MM:SS.ss или HH:MM:SS.ss.
    let parts: Vec<&str> = value.split(':').collect();
    let seconds: f64 = match parts.len() {
        2 => parts[1].parse().unwrap_or(0.0) + parts[0].parse::<f64>().unwrap_or(0.0) * 60.0,
        3 => {
            parts[2].parse().unwrap_or(0.0)
                + parts[1].parse::<f64>().unwrap_or(0.0) * 60.0
                + parts[0].parse::<f64>().unwrap_or(0.0) * 3600.0
        }
        _ => value.parse().unwrap_or(0.0),
    };
    seconds
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn records_observation_and_violations() {
        let mut monitor = RuntimeMonitor::new(100);
        monitor.record_process("sh -c 'echo hi'");
        monitor.record_file_op("read:/work/notes.txt");
        monitor.record_network("tcp://127.0.0.1:8080");
        monitor.note_output_bytes(500);
        monitor.note_output_bytes(500);
        monitor.note_timeout();
        let observation = monitor.into_observation();
        assert_eq!(observation.processes, vec!["sh -c 'echo hi'"]);
        assert_eq!(observation.file_operations, vec!["read:/work/notes.txt"]);
        assert_eq!(observation.network_connections, vec!["tcp://127.0.0.1:8080"]);
        assert_eq!(
            observation.violations,
            vec!["output_limit_exceeded", "timeout_exceeded"]
        );
    }

    #[test]
    fn no_violation_within_budget() {
        let mut monitor = RuntimeMonitor::new(100);
        monitor.note_output_bytes(99);
        assert!(monitor.into_observation().violations.is_empty());
    }

    #[test]
    fn parses_cputime_formats() {
        assert!((parse_cputime("1:02.50") - 62.5).abs() < 0.01);
        assert!((parse_cputime("1:00:00") - 3600.0).abs() < 0.01);
        assert!((parse_cputime("garbage")).abs() < 0.01);
    }

    #[tokio::test]
    async fn samples_own_process_best_effort() {
        let pid = std::process::id();
        let sampled = sample_process_resources(pid).await;
        assert!(sampled.is_none_or(|(rss, _)| rss > 0));
    }
}
