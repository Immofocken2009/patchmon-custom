import { useMutation, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, Power } from "lucide-react";
import { useId, useState } from "react";
import { useToast } from "../../contexts/ToastContext";
import { customErrorMessage, customPatchAPI } from "../../utils/customPatchApi";
import ModalPortal from "../ui/ModalPortal";

// LXC containers report the kernel of their node (...-pve), so only the host
// name can tell a node from a container.
const looksLikeProxmox = (name) => /^pve/i.test(name || "");

/**
 * "Reboot host" button with a type-the-name confirmation. The server refuses
 * when the agent is too old or offline, or a patch run is active; those
 * messages are shown in the dialog.
 */
export default function RebootHostButton({
	hostId,
	hostName,
	kernelVersion,
	capable,
	agentVersion,
}) {
	const toast = useToast();
	const queryClient = useQueryClient();
	const inputId = useId();
	const [open, setOpen] = useState(false);
	const [typed, setTyped] = useState("");
	const [error, setError] = useState("");

	const name = hostName || hostId;
	const proxmox = looksLikeProxmox(name);

	const reboot = useMutation({
		mutationFn: () => customPatchAPI.rebootHost(hostId),
		onSuccess: (res) => {
			toast.success(
				`Reboot requested. ${name} restarts in about ${res.data?.delay_s ?? 5} seconds and is offline for a moment.`,
			);
			queryClient.invalidateQueries({ queryKey: ["custom-patch-cmd", hostId] });
			close();
		},
		onError: (err) => setError(customErrorMessage(err)),
	});

	const close = () => {
		setOpen(false);
		setTyped("");
		setError("");
	};

	return (
		<>
			<button
				type="button"
				onClick={() => setOpen(true)}
				disabled={!capable}
				title={
					capable
						? "Reboot this host"
						: `Needs a -custom.2 or newer agent (this host runs ${agentVersion || "unknown"})`
				}
				className="btn-danger flex items-center gap-2 text-sm whitespace-nowrap disabled:opacity-50"
			>
				<Power className="h-4 w-4" />
				<span>Reboot host</span>
			</button>

			{open && (
				<ModalPortal>
					<div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
						<div className="bg-white dark:bg-secondary-800 rounded-lg shadow-xl w-full max-w-md">
							<div className="p-4 border-b border-secondary-200 dark:border-secondary-700">
								<h2 className="text-lg font-semibold text-secondary-900 dark:text-white flex items-center gap-2">
									<Power className="h-5 w-5 text-danger-600" />
									Reboot {name}?
								</h2>
							</div>
							<div className="p-4 space-y-3 text-sm text-secondary-700 dark:text-secondary-200">
								<p>
									The host restarts about 5 seconds after you confirm. Running
									services and sessions on it are interrupted.
								</p>
								{proxmox && (
									<div className="flex items-start gap-2 rounded-lg border border-red-300 bg-red-50 text-red-900 dark:bg-red-900/20 dark:border-red-700 dark:text-red-200 p-3">
										<AlertTriangle className="h-4 w-4 mt-0.5 flex-shrink-0" />
										<span>
											This looks like a <strong>Proxmox node</strong>. All VMs
											and containers running on it go down with it.
										</span>
									</div>
								)}
								<label htmlFor={inputId} className="block">
									Type <strong>{name}</strong> to confirm:
									<input
										id={inputId}
										type="text"
										value={typed}
										onChange={(e) => setTyped(e.target.value)}
										autoComplete="off"
										spellCheck={false}
										className="mt-1 w-full rounded-lg border border-secondary-300 dark:border-secondary-600 bg-white dark:bg-secondary-900 text-secondary-900 dark:text-white p-2"
									/>
								</label>
								{error && <p className="text-danger-600">{error}</p>}
							</div>
							<div className="flex justify-end gap-2 p-4 border-t border-secondary-200 dark:border-secondary-700">
								<button
									type="button"
									className="btn-outline px-4 min-h-[40px] text-sm"
									onClick={close}
								>
									Cancel
								</button>
								<button
									type="button"
									className="btn-danger px-4 min-h-[40px] text-sm"
									disabled={typed !== name || reboot.isPending}
									onClick={() => {
										setError("");
										reboot.mutate();
									}}
								>
									{reboot.isPending ? "Sending…" : "Reboot now"}
								</button>
							</div>
						</div>
					</div>
				</ModalPortal>
			)}
		</>
	);
}
