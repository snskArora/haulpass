# transport

Opens the byte streams the protocol runs on. `SSH` opens one SSH connection per stream and runs the agent on it; the password is asked once and kept in memory. The in-process transport for local targets and tests is `agent.Local`.
