import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, CheckCircle, HelpCircle, XCircle } from "lucide-react";
import { useAuth } from "../../contexts/AuthContext";
import { useToast } from "../../contexts/ToastContext";
import {
	customErrorMessage,
	customPatchAPI,
	parseCustomResult,
} from "../../utils/customPatchApi";

const FINISHED = new Set(["completed", "failed", "cancelled", "timed_out"]);

/** Shows the custom command attached to a patch run and what became of it. */
export default function RunCustomCommandInfo({ runId, runStatus, output }) {
	const { canManagePatching, canManageSettings } = useAuth();
	const toast = useToast();
	const queryClient = useQueryClient();
	const allowed = canManagePatching();
	const queryKey = ["custom-run-cmd", runId];

	const { data } = useQuery({
		queryKey,
		queryFn: () => customPatchAPI.getRunCommand(runId).then((r) => r.data),
		enabled: allowed && !!runId,
		retry: false,
	});
	const rearm = useMutation({
		mutationFn: () => customPatchAPI.rearmRunCommand(runId),
		onSuccess: () => toast.success("Command re-armed for the next patch run"),
		onError: (err) => toast.error(customErrorMessage(err)),
		onSettled: () =>
			queryClient.invalidateQueries({ queryKey: ["custom-patch-cmd"] }),
	});

	if (!allowed || !data?.has_command) return null;

	const exit = parseCustomResult(output);
	let tone = "slate";
	let Icon = HelpCircle;
	let label = "Command attached, waiting for the run";
	if (data.status === "skipped_agent_unsupported") {
		tone = "red";
		Icon = XCircle;
		label =
			"NOT executed: the agent on this host does not support custom commands. The command stays pending.";
	} else if (exit !== null) {
		const ok = exit === "0";
		tone = ok ? "green" : "red";
		Icon = ok ? CheckCircle : XCircle;
		label = ok
			? "Executed successfully (exit 0)"
			: `Finished with result: exit ${exit}`;
	} else if (FINISHED.has(runStatus)) {
		tone = "amber";
		Icon = AlertTriangle;
		label = "Not confirmed: the agent did not report a result for the command.";
	}
	const toneClass = {
		slate:
			"border-secondary-300 bg-secondary-50 text-secondary-800 dark:bg-secondary-800 dark:border-secondary-600 dark:text-secondary-100",
		green:
			"border-green-300 bg-green-50 text-green-900 dark:bg-green-900/20 dark:border-green-700 dark:text-green-200",
		red: "border-red-300 bg-red-50 text-red-900 dark:bg-red-900/20 dark:border-red-700 dark:text-red-200",
		amber:
			"border-amber-300 bg-amber-50 text-amber-900 dark:bg-amber-900/20 dark:border-amber-700 dark:text-amber-200",
	}[tone];

	return (
		<div className={`rounded-lg border p-3 mb-3 text-sm ${toneClass}`}>
			<div className="flex items-start gap-2">
				<Icon className="h-4 w-4 mt-0.5 flex-shrink-0" />
				<div className="flex-1 min-w-0">
					<div className="font-medium">Custom command: {label}</div>
					<pre className="mt-2 p-2 rounded bg-black/10 dark:bg-black/30 font-mono text-xs whitespace-pre-wrap break-words">
						{data.command}
					</pre>
					<div className="mt-1 text-xs opacity-80">
						sha256 {data.sha256?.slice(0, 16)}… · timeout {data.timeout_s}s
					</div>
				</div>
				{canManageSettings() && (
					<button
						type="button"
						className="btn-outline text-xs px-3 py-1.5 whitespace-nowrap"
						disabled={rearm.isPending}
						onClick={() => rearm.mutate()}
					>
						Re-arm
					</button>
				)}
			</div>
		</div>
	);
}
