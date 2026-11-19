import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, Terminal } from "lucide-react";
import { useEffect, useId, useState } from "react";
import { useAuth } from "../../contexts/AuthContext";
import { useToast } from "../../contexts/ToastContext";
import {
	CUSTOM_CMD_DEFAULT_TIMEOUT_S,
	CUSTOM_CMD_MAX_BYTES,
	commandByteLength,
	customErrorMessage,
	customPatchAPI,
} from "../../utils/customPatchApi";
import RebootHostButton from "./RebootHostButton";

/**
 * Host detail panel: a command that runs as root on this host after the NEXT
 * patch run (one-shot by default, optionally persistent).
 */
export default function CustomPatchCommandPanel({ hostId }) {
	const { canManagePatching, canManageSettings } = useAuth();
	const allowed = canManagePatching();
	const canEdit = allowed && canManageSettings();
	const queryClient = useQueryClient();
	const toast = useToast();
	const textId = useId();
	const timeoutId = useId();
	const persistentId = useId();
	const queryKey = ["custom-patch-cmd", hostId];

	const { data, isLoading, isError } = useQuery({
		queryKey,
		queryFn: () => customPatchAPI.getHostCommand(hostId).then((r) => r.data),
		enabled: allowed && !!hostId,
		retry: false,
	});

	const [text, setText] = useState("");
	const [persistent, setPersistent] = useState(false);
	const [minutes, setMinutes] = useState(CUSTOM_CMD_DEFAULT_TIMEOUT_S / 60);

	// biome-ignore lint/correctness/useExhaustiveDependencies: reset the draft only when the stored command changes.
	useEffect(() => {
		if (!data) return;
		setText(data.command || "");
		setPersistent(!!data.persistent);
		setMinutes(
			Math.round((data.timeout_s || CUSTOM_CMD_DEFAULT_TIMEOUT_S) / 60),
		);
	}, [data?.updated_at, data?.has_command, hostId]);

	const save = useMutation({
		mutationFn: () =>
			customPatchAPI.setHostCommand(hostId, {
				command: text,
				persistent,
				timeout_s: Math.round(Number(minutes) * 60) || 0,
			}),
		onSuccess: () => {
			toast.success("Command saved. It runs after the next patch run.");
			queryClient.invalidateQueries({ queryKey });
		},
		onError: (err) => toast.error(customErrorMessage(err)),
	});
	const clear = useMutation({
		mutationFn: () => customPatchAPI.clearHostCommand(hostId),
		onSuccess: () => {
			setText("");
			setPersistent(false);
			toast.success("Command removed");
			queryClient.invalidateQueries({ queryKey });
		},
		onError: (err) => toast.error(customErrorMessage(err)),
	});

	if (!allowed || isError) return null;
	if (isLoading || !data) return null;

	const bytes = commandByteLength(text);
	const tooLong = bytes > CUSTOM_CMD_MAX_BYTES;
	const dirty =
		text !== (data.command || "") ||
		persistent !== !!data.persistent ||
		Math.round(Number(minutes) * 60) !== (data.timeout_s || 0);

	return (
		<div className="card p-4 mb-6">
			<div className="flex flex-wrap items-center gap-2 mb-2">
				<Terminal className="h-5 w-5 text-primary-600" />
				<h3 className="text-base font-semibold text-secondary-900 dark:text-white">
					Custom command (next patch run)
				</h3>
				{data.has_command && (
					<span className="text-xs px-2 py-0.5 rounded-full bg-amber-100 text-amber-800 dark:bg-amber-900/40 dark:text-amber-200">
						{data.persistent ? "pending on every run" : "pending: next run"}
					</span>
				)}
				{canEdit && (
					<div className="ml-auto">
						<RebootHostButton
							hostId={hostId}
							hostName={data.friendly_name}
							kernelVersion={data.kernel_version}
							capable={!!data.reboot_capable}
							agentVersion={data.agent_version}
						/>
					</div>
				)}
			</div>

			{!data.agent_capable && (
				<div className="flex items-start gap-2 text-sm rounded-lg border border-amber-300 bg-amber-50 text-amber-900 dark:bg-amber-900/20 dark:border-amber-700 dark:text-amber-200 p-3 mb-3">
					<AlertTriangle className="h-4 w-4 mt-0.5 flex-shrink-0" />
					<span>
						The agent on this host
						{data.agent_version ? ` (${data.agent_version})` : ""} cannot run
						custom commands yet. Update it to a <code>-custom</code> agent build
						first; until then a pending command is kept but NOT executed.
					</span>
				</div>
			)}

			<p className="text-xs text-secondary-600 dark:text-white/70 mb-2">
				Runs as <strong>root</strong> on this host (via <code>/bin/sh -c</code>)
				after the package update succeeded. Output appears in the run output;
				the command text itself does not. Do not put secrets here.
			</p>

			<label
				htmlFor={textId}
				className="block text-sm font-medium text-secondary-700 dark:text-secondary-200 mb-1"
			>
				Command
			</label>
			<textarea
				id={textId}
				value={text}
				onChange={(e) => setText(e.target.value)}
				disabled={!canEdit}
				rows={4}
				spellCheck={false}
				placeholder="e.g. systemctl restart hister"
				className="w-full rounded-lg border border-secondary-300 dark:border-secondary-600 bg-white dark:bg-secondary-800 text-secondary-900 dark:text-white font-mono text-sm p-2 disabled:opacity-60"
			/>
			<div
				className={`text-xs mt-1 ${tooLong ? "text-danger-600" : "text-secondary-500 dark:text-white/60"}`}
			>
				{bytes} / {CUSTOM_CMD_MAX_BYTES} bytes
			</div>

			<div className="flex flex-wrap items-center gap-4 mt-3">
				<label
					htmlFor={persistentId}
					className="flex items-center gap-2 text-sm text-secondary-700 dark:text-secondary-200"
				>
					<input
						id={persistentId}
						type="checkbox"
						checked={persistent}
						onChange={(e) => setPersistent(e.target.checked)}
						disabled={!canEdit}
					/>
					Keep for every patch run (otherwise one-shot)
				</label>
				<label
					htmlFor={timeoutId}
					className="flex items-center gap-2 text-sm text-secondary-700 dark:text-secondary-200"
				>
					Timeout (min)
					<input
						id={timeoutId}
						type="number"
						min={1}
						max={30}
						value={minutes}
						onChange={(e) => setMinutes(e.target.value)}
						disabled={!canEdit}
						className="w-20 rounded-lg border border-secondary-300 dark:border-secondary-600 bg-white dark:bg-secondary-800 text-secondary-900 dark:text-white p-1 text-sm"
					/>
				</label>
			</div>

			{data.has_command && data.set_by && (
				<p className="text-xs text-secondary-500 dark:text-white/60 mt-2">
					Last set {data.updated_at ? `at ${data.updated_at}` : ""}
				</p>
			)}

			{canEdit ? (
				<div className="flex gap-2 mt-3">
					<button
						type="button"
						className="btn-primary min-h-[40px] px-4 text-sm"
						disabled={!text.trim() || tooLong || !dirty || save.isPending}
						onClick={() => save.mutate()}
					>
						{save.isPending ? "Saving..." : "Save"}
					</button>
					{data.has_command && (
						<button
							type="button"
							className="btn-outline min-h-[40px] px-4 text-sm"
							disabled={clear.isPending}
							onClick={() => clear.mutate()}
						>
							Remove
						</button>
					)}
				</div>
			) : (
				<p className="text-xs text-secondary-500 dark:text-white/60 mt-3">
					Setting a command requires the “manage settings” permission.
				</p>
			)}
		</div>
	);
}
