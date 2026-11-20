// Custom patch-command extension API (not part of upstream PatchMon).
import api from "./api";

export const CUSTOM_CMD_MAX_BYTES = 4096;
export const CUSTOM_CMD_DEFAULT_TIMEOUT_S = 600;

export const customPatchAPI = {
	getHostCommand: (hostId) =>
		api.get(`/custom/hosts/${encodeURIComponent(hostId)}/patch-command`),
	setHostCommand: (hostId, body) =>
		api.put(`/custom/hosts/${encodeURIComponent(hostId)}/patch-command`, body),
	clearHostCommand: (hostId) =>
		api.delete(`/custom/hosts/${encodeURIComponent(hostId)}/patch-command`),
	listHostCommands: (hostIds) =>
		api.get("/custom/patch-commands", {
			params: { host_ids: hostIds.join(",") },
		}),
	updaterStatus: () => api.get("/custom/updater/status"),
	updaterRun: () => api.post("/custom/updater/run"),
	listAutoGroups: () => api.get("/custom/autopatch/groups"),
	setAutoGroup: (groupId, body) =>
		api.put(`/custom/autopatch/groups/${encodeURIComponent(groupId)}`, body),
	rebootHost: (hostId) =>
		api.post(`/custom/hosts/${encodeURIComponent(hostId)}/reboot`),
	getRunCommand: (runId) =>
		api.get(`/custom/patching/runs/${encodeURIComponent(runId)}/command`),
	rearmRunCommand: (runId) =>
		api.post(
			`/custom/patching/runs/${encodeURIComponent(runId)}/command/rearm`,
		),
};

export const customErrorMessage = (err) =>
	err?.response?.data?.error || err?.message || "Request failed";

export const commandByteLength = (text) =>
	new TextEncoder().encode(text).length;

// Sentinel line printed by the custom agent after the command ran.
const RESULT_RE = /\[custom-command\] result exit=(\S+)/;
export const parseCustomResult = (output) => {
	const m = RESULT_RE.exec(output || "");
	return m ? m[1] : null;
};
