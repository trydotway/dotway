interface PermissionAnswer {
  id: string;
  state: string;
  restartRequired: boolean;
}

interface RestartAgentStatus {
  serviceRunning: boolean;
  connectionPending: boolean;
  state: string;
}

export function restartAvailability(status: RestartAgentStatus, required: boolean, restarting: boolean, confirming: boolean) {
  return {
    visible: status.serviceRunning || required || restarting || confirming,
    disabled: !status.serviceRunning || status.connectionPending || restarting || confirming,
  };
}

// RPC completion alone does not mean the replacement Agent has reconnected.
// A manual restart has no permission request to confirm; do not claim a new grant.
export function restartOutcome(fresh: boolean, status: RestartAgentStatus, requested: readonly string[], permissions: readonly PermissionAnswer[]): "waiting" | "reconnected" | "granted" | "not_granted" {
  if (!fresh || !status.serviceRunning || status.connectionPending || status.state !== "Connected") return "waiting";
  if (!requested.length) return "reconnected";
  return restartedPermissionState(requested, permissions);
}

// Only the permissions that needed this restart can confirm its outcome.
// An unrelated missing permission still allows capture with Screen Recording.
export function restartedPermissionState(
  requested: readonly string[],
  permissions: readonly PermissionAnswer[],
): "waiting" | "granted" | "not_granted" {
  if (requested.length === 0) return "waiting";
  const answers = requested.map((id) => permissions.find((item) => item.id === id));
  if (answers.some((item) => item?.state === "not_granted")) return "not_granted";
  return answers.every((item) => item?.state === "granted" && !item.restartRequired)
    ? "granted" : "waiting";
}
