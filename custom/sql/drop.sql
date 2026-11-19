-- Removes everything the custom extension created. Safe with the stock server:
-- it never reads these tables. Run only when you no longer use the custom image.
DROP TABLE IF EXISTS custom_pm_run_patch_cmd;
DROP TABLE IF EXISTS custom_pm_host_patch_cmd;
