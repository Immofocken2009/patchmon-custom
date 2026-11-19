import { useQuery } from "@tanstack/react-query";
import { AlertTriangle, Wrench, X } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { useToast } from "../../contexts/ToastContext";
import { dashboardAPI } from "../../utils/api";
import {
	CUSTOM_CMD_DEFAULT_TIMEOUT_S,
	CUSTOM_CMD_MAX_BYTES,
	commandByteLength,
	customErrorMessage,
	customPatchAPI,
} from "../../utils/customPatchApi";
import PatchWizard from "../PatchWizard";
import ModalPortal from "../ui/ModalPortal";

const isWindows = (osType) => /windows/i.test(osType || "");

/**
 * Bulk "Patch selected" flow, two stages:
 *   1. confirm the host list and (optionally) give EACH host its own custom
 *      command (runs as root after that host's next patch run);
 *   2. hand over to the stock PatchWizard (patch_all, locked hosts), which does
 *      the per-host triggering, 409 handling, policy timing and result report.
 */
export default function BulkPatchLauncher({
	isOpen,
	onClose,
	selectedIds,
	knownHosts,
	onDone,
}) {
	const toast = useToast();
	const [stage, setStage] = useState("confirm");
	const [drafts, setDrafts] = useState({}); // id -> { text, persistent }
	const [bulkText, setBulkText] = useState("");
	const [saving, setSaving] = useState(false);
	const [errors, setErrors] = useState({});

	const ids = useMemo(() => [...new Set(selectedIds || [])], [selectedIds]);
	const known = useMemo(() => {
		const m = new Map();
		for (const h of knownHosts || []) m.set(h.id, h);
		return m;
	}, [knownHosts]);
	const missing = useMemo(
		() => ids.filter((id) => !known.has(id)),
		[ids, known],
	);

	// Hosts selected on another page are not in the loaded list: fetch them.
	const { data: fetchedHosts } = useQuery({
		queryKey: ["custom-bulk-missing", missing.join(",")],
		enabled: isOpen && missing.length > 0,
		queryFn: async () => {
			const out = {};
			await Promise.all(
				missing.map(async (id) => {
					try {
						const r = await dashboardAPI.getHostDetail(id);
						out[id] = r.data?.host ?? r.data;
					} catch {
						/* fall back to the id */
					}
				}),
			);
			return out;
		},
	});

	const { data: cmdInfo, isLoading } = useQuery({
		queryKey: ["custom-bulk-info", ids.join(",")],
		enabled: isOpen && ids.length > 0,
		queryFn: () =>
			customPatchAPI.listHostCommands(ids).then((r) => r.data.items),
	});

	const hostRows = useMemo(
		() =>
			ids.map((id) => {
				const h = known.get(id) || fetchedHosts?.[id] || {};
				const info = cmdInfo?.[id];
				return {
					id,
					friendly_name: h.friendly_name || h.hostname || id,
					hostname: h.hostname || "",
					os_type: h.os_type || "",
					info,
					capable: !!info?.agent_capable && !isWindows(h.os_type),
				};
			}),
		[ids, known, fetchedHosts, cmdInfo],
	);

	// Reset when the dialog opens, prefill with already pending commands.
	// biome-ignore lint/correctness/useExhaustiveDependencies: prefill once per open + data load.
	useEffect(() => {
		if (!isOpen) {
			setStage("confirm");
			setDrafts({});
			setBulkText("");
			setErrors({});
			return;
		}
		if (!cmdInfo) return;
		setDrafts((prev) => {
			const next = { ...prev };
			for (const id of ids) {
				if (next[id]) continue;
				const i = cmdInfo[id];
				next[id] = {
					text: i?.command || "",
					persistent: !!i?.persistent,
				};
			}
			return next;
		});
	}, [isOpen, cmdInfo]);

	if (!isOpen) return null;

	const setDraft = (id, patch) =>
		setDrafts((d) => ({ ...d, [id]: { ...d[id], ...patch } }));

	const applyToAll = () => {
		setDrafts((d) => {
			const next = { ...d };
			for (const r of hostRows) {
				if (r.capable) next[r.id] = { ...next[r.id], text: bulkText };
			}
			return next;
		});
	};

	const invalid = hostRows.some(
		(r) =>
			r.capable &&
			commandByteLength(drafts[r.id]?.text || "") > CUSTOM_CMD_MAX_BYTES,
	);

	// Persist per-host commands first, then continue to the wizard.
	const proceed = async () => {
		setSaving(true);
		setErrors({});
		const failed = {};
		await Promise.all(
			hostRows
				.filter((r) => r.capable)
				.map(async (r) => {
					const d = drafts[r.id] || { text: "", persistent: false };
					const had = !!r.info?.has_command;
					const text = d.text || "";
					try {
						if (!text.trim()) {
							if (had) await customPatchAPI.clearHostCommand(r.id);
						} else if (
							text !== (r.info?.command || "") ||
							!!d.persistent !== !!r.info?.persistent
						) {
							await customPatchAPI.setHostCommand(r.id, {
								command: text,
								persistent: !!d.persistent,
								timeout_s: r.info?.timeout_s || CUSTOM_CMD_DEFAULT_TIMEOUT_S,
							});
						}
					} catch (err) {
						failed[r.id] = customErrorMessage(err);
					}
				}),
		);
		setSaving(false);
		if (Object.keys(failed).length > 0) {
			setErrors(failed);
			toast.error(
				"Some commands could not be saved. Fix them or clear the field, then continue.",
			);
			return;
		}
		setStage("wizard");
	};

	if (stage === "wizard") {
		return (
			<PatchWizard
				isOpen
				mode="trigger"
				patchType="patch_all"
				lockHosts
				presetHosts={hostRows.map((r) => ({
					id: r.id,
					friendly_name: r.friendly_name,
					hostname: r.hostname,
					os_type: r.os_type,
				}))}
				onClose={onClose}
				onSuccess={(...args) => onDone?.(...args)}
			/>
		);
	}

	const noCap = hostRows.filter((r) => !r.capable && r.info).length;

	return (
		<ModalPortal>
			<div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
				<div className="bg-white dark:bg-secondary-800 rounded-lg shadow-xl w-full max-w-3xl max-h-[90vh] flex flex-col">
					<div className="flex items-center justify-between p-4 border-b border-secondary-200 dark:border-secondary-700">
						<h2 className="text-lg font-semibold text-secondary-900 dark:text-white flex items-center gap-2">
							<Wrench className="h-5 w-5" />
							Patch {ids.length} host{ids.length !== 1 ? "s" : ""}
						</h2>
						<button
							type="button"
							onClick={onClose}
							className="p-1 text-secondary-500 hover:text-secondary-800 dark:text-white/70"
							aria-label="Close"
						>
							<X className="h-5 w-5" />
						</button>
					</div>

					<div className="p-4 overflow-y-auto space-y-3">
						<p className="text-sm text-secondary-600 dark:text-white/80">
							All selected hosts get a full “Patch all”. Offline hosts keep the
							run queued and are retried every 5 minutes. Hosts that already
							have an active run are reported and skipped. Optionally give each
							host its own command; it runs as <strong>root</strong> after that
							host's patch run.
						</p>

						{noCap > 0 && (
							<div className="flex items-start gap-2 text-sm rounded-lg border border-amber-300 bg-amber-50 text-amber-900 dark:bg-amber-900/20 dark:border-amber-700 dark:text-amber-200 p-3">
								<AlertTriangle className="h-4 w-4 mt-0.5 flex-shrink-0" />
								<span>
									{noCap} host{noCap !== 1 ? "s" : ""} cannot run custom
									commands (stock agent or Windows). They are patched normally;
									the command field is disabled.
								</span>
							</div>
						)}

						<div className="flex gap-2">
							<input
								type="text"
								value={bulkText}
								onChange={(e) => setBulkText(e.target.value)}
								placeholder="Same command for all capable hosts (optional)"
								className="flex-1 rounded-lg border border-secondary-300 dark:border-secondary-600 bg-white dark:bg-secondary-900 text-secondary-900 dark:text-white font-mono text-sm p-2"
							/>
							<button
								type="button"
								className="btn-outline px-3 text-sm"
								onClick={applyToAll}
								disabled={!bulkText.trim()}
							>
								Apply to all
							</button>
						</div>

						{isLoading ? (
							<p className="text-sm text-secondary-500">Loading…</p>
						) : (
							<ul className="space-y-3">
								{hostRows.map((r) => {
									const d = drafts[r.id] || { text: "", persistent: false };
									const bytes = commandByteLength(d.text || "");
									return (
										<li
											key={r.id}
											className="rounded-lg border border-secondary-200 dark:border-secondary-700 p-3"
										>
											<div className="flex flex-wrap items-center justify-between gap-2">
												<span className="text-sm font-medium text-secondary-900 dark:text-white">
													{r.friendly_name}
												</span>
												<span className="text-xs text-secondary-500 dark:text-white/60">
													{r.info?.agent_version
														? `agent ${r.info.agent_version}`
														: ""}
													{r.info && !r.capable ? " · no custom commands" : ""}
												</span>
											</div>
											<textarea
												rows={2}
												spellCheck={false}
												value={d.text}
												disabled={!r.capable}
												onChange={(e) =>
													setDraft(r.id, { text: e.target.value })
												}
												placeholder={
													r.capable
														? "Command for this host (optional)"
														: "Not available for this host"
												}
												className="mt-2 w-full rounded-lg border border-secondary-300 dark:border-secondary-600 bg-white dark:bg-secondary-900 text-secondary-900 dark:text-white font-mono text-xs p-2 disabled:opacity-50"
											/>
											<div className="flex items-center justify-between mt-1">
												<label className="flex items-center gap-2 text-xs text-secondary-600 dark:text-white/70">
													<input
														type="checkbox"
														disabled={!r.capable}
														checked={!!d.persistent}
														onChange={(e) =>
															setDraft(r.id, { persistent: e.target.checked })
														}
													/>
													keep for every run
												</label>
												<span
													className={`text-xs ${bytes > CUSTOM_CMD_MAX_BYTES ? "text-danger-600" : "text-secondary-500 dark:text-white/60"}`}
												>
													{bytes} / {CUSTOM_CMD_MAX_BYTES}
												</span>
											</div>
											{errors[r.id] && (
												<p className="mt-1 text-xs text-danger-600">
													{errors[r.id]}
												</p>
											)}
										</li>
									);
								})}
							</ul>
						)}
					</div>

					<div className="flex justify-end gap-2 p-4 border-t border-secondary-200 dark:border-secondary-700">
						<button
							type="button"
							className="btn-outline px-4 min-h-[40px] text-sm"
							onClick={onClose}
						>
							Cancel
						</button>
						<button
							type="button"
							className="btn-primary px-4 min-h-[40px] text-sm"
							disabled={saving || isLoading || invalid}
							onClick={proceed}
						>
							{saving ? "Saving…" : "Continue to patching"}
						</button>
					</div>
				</div>
			</div>
		</ModalPortal>
	);
}
