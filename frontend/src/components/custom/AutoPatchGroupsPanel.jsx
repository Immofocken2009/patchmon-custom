import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { Zap } from "lucide-react";
import { useId, useState } from "react";
import { useAuth } from "../../contexts/AuthContext";
import { useToast } from "../../contexts/ToastContext";
import { customErrorMessage, customPatchAPI } from "../../utils/customPatchApi";

const QUERY_KEY = ["custom-autopatch-groups"];

function GroupRow({ group, canEdit }) {
	const queryClient = useQueryClient();
	const toast = useToast();
	const enabledId = useId();
	const pveId = useId();
	const cooldownId = useId();
	const [cooldown, setCooldown] = useState(group.cooldown_min);

	const save = useMutation({
		mutationFn: (patch) =>
			customPatchAPI.setAutoGroup(group.group_id, {
				enabled: group.enabled,
				cooldown_min: Number(cooldown) || 30,
				exclude_pve: group.exclude_pve,
				...patch,
			}),
		onSuccess: () => queryClient.invalidateQueries({ queryKey: QUERY_KEY }),
		onError: (err) => toast.error(customErrorMessage(err)),
	});

	const cooldownDirty = Number(cooldown) !== group.cooldown_min;

	return (
		<div className="border border-secondary-200 dark:border-secondary-700 rounded-lg p-3">
			<div className="flex flex-wrap items-center gap-3">
				<label
					htmlFor={enabledId}
					className="flex items-center gap-2 font-medium text-secondary-900 dark:text-white"
				>
					<input
						id={enabledId}
						type="checkbox"
						checked={group.enabled}
						disabled={!canEdit || save.isPending}
						onChange={(e) => save.mutate({ enabled: e.target.checked })}
					/>
					{group.name}
				</label>
				<span className="text-xs text-secondary-500 dark:text-white/60">
					{group.members} hosts, {group.with_updates} with updates right now
				</span>
				{group.enabled && (
					<span className="text-xs px-2 py-0.5 rounded-full bg-green-100 text-green-800 dark:bg-green-900/40 dark:text-green-200">
						auto-patch on
					</span>
				)}
			</div>
			{group.enabled && (
				<div className="flex flex-wrap items-center gap-4 mt-2 text-sm text-secondary-700 dark:text-secondary-200">
					<label htmlFor={pveId} className="flex items-center gap-2">
						<input
							id={pveId}
							type="checkbox"
							checked={group.exclude_pve}
							disabled={!canEdit || save.isPending}
							onChange={(e) => save.mutate({ exclude_pve: e.target.checked })}
						/>
						Skip Proxmox nodes
					</label>
					<label htmlFor={cooldownId} className="flex items-center gap-2">
						Min. minutes between runs
						<input
							id={cooldownId}
							type="number"
							min={5}
							max={10080}
							value={cooldown}
							disabled={!canEdit}
							onChange={(e) => setCooldown(e.target.value)}
							className="w-24 rounded-lg border border-secondary-300 dark:border-secondary-600 bg-white dark:bg-secondary-800 text-secondary-900 dark:text-white p-1 text-sm"
						/>
					</label>
					{canEdit && cooldownDirty && (
						<button
							type="button"
							className="btn-primary min-h-[32px] px-3 text-sm"
							disabled={save.isPending}
							onClick={() => save.mutate({})}
						>
							Save
						</button>
					)}
				</div>
			)}
		</div>
	);
}

/**
 * Patching > Policies: switch on "patch as soon as the agent reports updates"
 * per host group. Runs honour the patch policy (delay / fixed time) of the host.
 */
export default function AutoPatchGroupsPanel() {
	const { canManagePatching, canManageSettings } = useAuth();
	const allowed = canManagePatching();
	const canEdit = allowed && canManageSettings();

	const { data, isLoading, isError } = useQuery({
		queryKey: QUERY_KEY,
		queryFn: () => customPatchAPI.listAutoGroups().then((r) => r.data),
		enabled: allowed,
		retry: false,
		refetchInterval: 60000,
	});

	if (!allowed || isError || isLoading || !data) return null;

	return (
		<div className="card p-4 mt-6">
			<div className="flex items-center gap-2 mb-1">
				<Zap className="h-5 w-5 text-primary-600" />
				<h3 className="text-base font-semibold text-secondary-900 dark:text-white">
					Auto-patch by host group
				</h3>
			</div>
			<p className="text-xs text-secondary-600 dark:text-white/70 mb-3">
				Hosts in a switched-on group get a "Patch all" run created automatically
				once their agent reports updates and is online. The patch policy that
				applies to the host (delay or fixed time) and its custom command are
				used exactly like for a manual run. Updates that cannot be installed
				(held back) do not cause a loop: another run starts only when new
				package versions show up.
			</p>
			<div className="space-y-2">
				{data.groups.length === 0 && (
					<p className="text-sm text-secondary-500">No host groups yet.</p>
				)}
				{data.groups.map((g) => (
					<GroupRow
						key={`${g.group_id}-${g.cooldown_min}-${g.enabled}-${g.exclude_pve}`}
						group={g}
						canEdit={canEdit}
					/>
				))}
			</div>
		</div>
	);
}
