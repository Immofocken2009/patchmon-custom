import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AlertTriangle, CheckCircle, Loader2, RefreshCw } from "lucide-react";
import { useState } from "react";
import { useAuth } from "../../contexts/AuthContext";
import { useToast } from "../../contexts/ToastContext";
import { customErrorMessage, customPatchAPI } from "../../utils/customPatchApi";
import ModalPortal from "../ui/ModalPortal";

const QUERY_KEY = ["custom-updater-status"];

const ACTION_TEXT = {
	full: "Rebase the custom changes onto the new upstream release, build the image on GitHub, then deploy it.",
	deploy: "Deploy the newer custom image that is already built.",
};

/**
 * Settings > Server Version: one button that applies a new upstream release to
 * the custom build (rebase, CI build) and deploys the image. The work is done by
 * the updater service on the Docker host; this panel only starts it and shows
 * its progress.
 */
export default function CustomUpdaterPanel() {
	const { canManageSettings } = useAuth();
	const allowed = canManageSettings();
	const toast = useToast();
	const queryClient = useQueryClient();
	const [confirmOpen, setConfirmOpen] = useState(false);

	const { data, isError } = useQuery({
		queryKey: QUERY_KEY,
		queryFn: () => customPatchAPI.updaterStatus().then((r) => r.data),
		enabled: allowed,
		// Keep asking while a job runs; the server itself restarts during deploy.
		refetchInterval: (q) =>
			q.state.data?.job?.status === "running" ? 4000 : 60000,
		retry: true,
	});

	const run = useMutation({
		mutationFn: () => customPatchAPI.updaterRun(),
		onSuccess: () => {
			setConfirmOpen(false);
			toast.success("Update started");
			queryClient.invalidateQueries({ queryKey: QUERY_KEY });
		},
		onError: (err) => {
			setConfirmOpen(false);
			toast.error(customErrorMessage(err));
		},
	});

	if (!allowed) return null;

	const plan = data?.plan;
	const job = data?.job;
	const running = job?.status === "running";
	const canRun =
		data?.reachable && ["full", "deploy"].includes(plan?.action) && !running;

	return (
		<div className="bg-secondary-50 dark:bg-secondary-700 rounded-lg p-6 mt-6">
			<div className="flex items-center gap-2 mb-2">
				<RefreshCw className="h-5 w-5 text-primary-600" />
				<h3 className="text-base font-semibold text-secondary-900 dark:text-white">
					Custom build update
				</h3>
			</div>

			{isError && !data && (
				<p className="text-sm text-secondary-600 dark:text-white/70">
					The server is not answering (it may be restarting). Waiting...
				</p>
			)}

			{data && data.configured === false && (
				<p className="text-sm text-secondary-600 dark:text-white/70">
					The update service is not set up on the host. See{" "}
					<code>custom/README.md</code> ("One-click update").
				</p>
			)}

			{data?.configured && data.reachable === false && (
				<div className="flex items-start gap-2 text-sm rounded-lg border border-amber-300 bg-amber-50 text-amber-900 dark:bg-amber-900/20 dark:border-amber-700 dark:text-amber-200 p-3">
					<AlertTriangle className="h-4 w-4 mt-0.5 flex-shrink-0" />
					<span>{data.error || "Update service not reachable."}</span>
				</div>
			)}

			{data?.reachable && plan && (
				<dl className="grid grid-cols-1 sm:grid-cols-3 gap-3 text-sm mb-4">
					<div>
						<dt className="text-secondary-500 dark:text-white/60">Running</dt>
						<dd className="font-mono text-secondary-900 dark:text-white">
							{plan.running || "unknown"}
						</dd>
					</div>
					<div>
						<dt className="text-secondary-500 dark:text-white/60">
							Newest upstream release
						</dt>
						<dd className="font-mono text-secondary-900 dark:text-white">
							{plan.upstream_latest || "unknown"}
						</dd>
					</div>
					<div>
						<dt className="text-secondary-500 dark:text-white/60">
							Newest custom image
						</dt>
						<dd className="font-mono text-secondary-900 dark:text-white">
							{plan.image_latest || "unknown"}
						</dd>
					</div>
				</dl>
			)}

			{data?.reachable && plan && (
				<p className="text-sm text-secondary-700 dark:text-secondary-200 mb-3">
					{plan.reason}
					{canRun ? `: ${ACTION_TEXT[plan.action]}` : ""}
				</p>
			)}

			{data?.reachable && (
				<button
					type="button"
					className="btn-primary min-h-[40px] px-4 text-sm"
					disabled={!canRun || run.isPending}
					onClick={() => setConfirmOpen(true)}
				>
					{running ? "Update running..." : "Apply update, build and deploy"}
				</button>
			)}

			{job && job.status !== "idle" && (
				<div className="mt-4">
					<div className="flex items-center gap-2 text-sm font-medium text-secondary-900 dark:text-white mb-1">
						{job.status === "running" && (
							<Loader2 className="h-4 w-4 animate-spin" />
						)}
						{job.status === "success" && (
							<CheckCircle className="h-4 w-4 text-green-600" />
						)}
						{["failed", "interrupted"].includes(job.status) && (
							<AlertTriangle className="h-4 w-4 text-danger-600" />
						)}
						<span>
							{job.status}
							{job.step ? `: ${job.step}` : ""}
						</span>
					</div>
					{job.error && (
						<p className="text-sm text-danger-600 mb-2">{job.error}</p>
					)}
					{job.status === "success" && (
						<button
							type="button"
							className="btn-secondary min-h-[32px] px-3 text-sm mb-2"
							onClick={() => window.location.reload()}
						>
							Reload page (new version)
						</button>
					)}
					<pre className="text-xs font-mono bg-white dark:bg-secondary-800 border border-secondary-200 dark:border-secondary-600 rounded p-2 max-h-56 overflow-auto whitespace-pre-wrap">
						{(job.log || []).join("\n")}
					</pre>
				</div>
			)}

			{confirmOpen && (
				<ModalPortal>
					<div className="fixed inset-0 z-50 flex items-center justify-center bg-black/50 p-4">
						<div className="w-full max-w-md rounded-lg bg-white dark:bg-secondary-800 p-5 shadow-xl">
							<h4 className="text-base font-semibold text-secondary-900 dark:text-white mb-2">
								Apply update?
							</h4>
							<p className="text-sm text-secondary-700 dark:text-secondary-200 mb-2">
								{ACTION_TEXT[plan?.action]}
							</p>
							<ul className="text-sm text-secondary-700 dark:text-secondary-200 list-disc ml-5 mb-4 space-y-1">
								<li>A database backup is made before anything changes.</li>
								<li>
									PatchMon restarts and is unavailable for about a minute.
								</li>
								<li>
									If the new server does not become healthy, the old image is
									started again.
								</li>
								<li>
									Hosts then pick up the new agent through auto-update, if it is
									on.
								</li>
							</ul>
							<div className="flex justify-end gap-2">
								<button
									type="button"
									className="btn-secondary min-h-[36px] px-3 text-sm"
									onClick={() => setConfirmOpen(false)}
								>
									Cancel
								</button>
								<button
									type="button"
									className="btn-primary min-h-[36px] px-3 text-sm"
									disabled={run.isPending}
									onClick={() => run.mutate()}
								>
									{run.isPending ? "Starting..." : "Apply now"}
								</button>
							</div>
						</div>
					</div>
				</ModalPortal>
			)}
		</div>
	);
}
