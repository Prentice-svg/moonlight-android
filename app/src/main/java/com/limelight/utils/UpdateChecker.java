package com.limelight.utils;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.ActivityNotFoundException;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.res.Configuration;
import android.net.Uri;
import android.os.Build;
import android.preference.PreferenceManager;
import android.text.TextUtils;
import android.view.LayoutInflater;
import android.view.View;
import android.widget.TextView;
import android.widget.Toast;

import com.google.gson.Gson;
import com.google.gson.annotations.SerializedName;
import com.limelight.BuildConfig;
import com.limelight.R;
import com.limelight.ui.AppDialog;

import java.io.IOException;
import java.util.ArrayList;
import java.util.List;
import java.util.concurrent.TimeUnit;

import okhttp3.Call;
import okhttp3.Callback;
import okhttp3.OkHttpClient;
import okhttp3.Request;
import okhttp3.Response;

/**
 * Self-hosted OTA UpdateChecker pointing exclusively to the user's private Chengdu server
 * (https://derp.prentice.top/hub/api/app-version.json).
 * All legacy axixi.top / Quark Pan / Baidu Pan URLs have been completely removed.
 */
public final class UpdateChecker {

    public static final String UPDATE_CONFIG_URL = "https://derp.prentice.top/hub/api/app-version.json";
    public static final String DEFAULT_DOWNLOAD_URL = "https://derp.prentice.top/hub/releases/P2PLink-Moonlight-Android.apk";
    private static final String PREF_SKIPPED_UPDATE_CODE = "pref_p2p_skipped_update_code";

    private static final OkHttpClient CLIENT = new OkHttpClient.Builder()
            .connectTimeout(6, TimeUnit.SECONDS)
            .readTimeout(8, TimeUnit.SECONDS)
            .writeTimeout(8, TimeUnit.SECONDS)
            .callTimeout(12, TimeUnit.SECONDS)
            .build();
    private static final Gson GSON = new Gson();

    private UpdateChecker() {
    }

    public interface VersionHistoryCallback {
        void onLoaded(List<VersionEntry> entries);

        void onError();
    }

    public static final class VersionEntry {
        private final int code;
        private final String versionName;
        private final String description;
        private final boolean latest;

        private VersionEntry(int code, String versionName, String description, boolean latest) {
            this.code = code;
            this.versionName = versionName;
            this.description = description;
            this.latest = latest;
        }

        public int getCode() {
            return code;
        }

        public String getVersionName() {
            return versionName;
        }

        public String getDescription() {
            return description;
        }

        public boolean isLatest() {
            return latest;
        }
    }

    public static void checkForUpdates(Activity activity, boolean interactive) {
        if (activity == null || activity.isFinishing()) {
            return;
        }
        SpinnerDialog spinner = null;
        if (interactive) {
            spinner = SpinnerDialog.displayDialog(activity, "检查更新", "正在连接私有服务器检查版本...", false);
        }

        final SpinnerDialog finalSpinner = spinner;
        Request request = new Request.Builder()
                .url(UPDATE_CONFIG_URL)
                .get()
                .build();

        CLIENT.newCall(request).enqueue(new Callback() {
            @Override
            public void onFailure(Call call, IOException e) {
                runOnUiThreadSafely(activity, () -> {
                    dismissSpinner(finalSpinner);
                    if (interactive) {
                        showToast(activity, "检查更新失败，请检查网络连接");
                    }
                });
            }

            @Override
            public void onResponse(Call call, Response response) throws IOException {
                AndroidRelease latest = null;
                try (Response ignored = response) {
                    if (response.isSuccessful() && response.body() != null) {
                        ManifestResponse parsed = GSON.fromJson(response.body().string(), ManifestResponse.class);
                        if (parsed != null) {
                            latest = parsed.android;
                        }
                    }
                } catch (Exception ignored) {
                }

                final AndroidRelease finalLatest = latest;
                runOnUiThreadSafely(activity, () -> {
                    dismissSpinner(finalSpinner);
                    handleUpdateResponse(activity, finalLatest, interactive);
                });
            }
        });
    }

    public static void loadVersionHistory(Activity activity, VersionHistoryCallback callback) {
        if (activity == null || callback == null) {
            return;
        }
        List<VersionEntry> list = new ArrayList<>();
        list.add(new VersionEntry(
                BuildConfig.VERSION_CODE,
                BuildConfig.VERSION_NAME,
                "当前运行自建 P2P·月光 版本",
                true));
        runOnUiThreadSafely(activity, () -> callback.onLoaded(list));
    }

    private static void handleUpdateResponse(Activity activity, AndroidRelease latest, boolean interactive) {
        if (latest == null || latest.versionCode <= 0) {
            if (interactive) {
                showToast(activity, "当前已是最新版本（v" + BuildConfig.VERSION_NAME + "）");
            }
            return;
        }

        if (latest.versionCode <= BuildConfig.VERSION_CODE) {
            if (interactive) {
                showToast(activity, "当前已是最新版本（v" + BuildConfig.VERSION_NAME + "）");
            }
            return;
        }

        if (!interactive && !latest.force && latest.versionCode <= getSkippedUpdateCode(activity)) {
            return;
        }

        showUpdateDialog(activity, latest, interactive);
    }

    private static void showUpdateDialog(Activity activity, AndroidRelease latest, boolean interactive) {
        if (activity == null || activity.isFinishing()) {
            return;
        }
        View dialogView = LayoutInflater.from(activity).inflate(R.layout.dialog_update_prompt, null, false);

        TextView versionsView = dialogView.findViewById(R.id.tv_update_versions);
        TextView descView = dialogView.findViewById(R.id.tv_update_desc);
        View skipRow = dialogView.findViewById(R.id.layout_skip_row);
        View skipButton = dialogView.findViewById(R.id.btn_skip_update);
        View cancelButton = dialogView.findViewById(R.id.btn_cancel_update);
        View downloadButton = dialogView.findViewById(R.id.btn_download_update);

        String verName = TextUtils.isEmpty(latest.versionName) ? String.valueOf(latest.versionCode) : latest.versionName;
        versionsView.setText("当前版本：v" + BuildConfig.VERSION_NAME + " (Build " + BuildConfig.VERSION_CODE + ")"
                + "\n最新版本：v" + verName + " (Build " + latest.versionCode + ")");
        descView.setText(TextUtils.isEmpty(latest.releaseNotes) ? "发现私有服务器新版本，点击立即下载安装。" : latest.releaseNotes.trim());
        skipRow.setVisibility((interactive || latest.force) ? View.GONE : View.VISIBLE);

        AlertDialog dialog = AppDialog.createCustomDialog(activity, dialogView, !latest.force);
        if (dialog == null) {
            return;
        }

        final String url = TextUtils.isEmpty(latest.downloadUrl) ? DEFAULT_DOWNLOAD_URL : latest.downloadUrl;

        skipButton.setOnClickListener(v -> {
            saveSkippedUpdateCode(activity, latest.versionCode);
            dialog.dismiss();
        });
        cancelButton.setOnClickListener(v -> dialog.dismiss());
        downloadButton.setOnClickListener(v -> {
            dialog.dismiss();
            openUrl(activity, url);
        });

        boolean portrait = activity.getResources().getConfiguration().orientation
                == Configuration.ORIENTATION_PORTRAIT;
        AppDialog.showCustomDialog(
                activity,
                dialog,
                portrait ? 0.88f : 0.68f,
                portrait ? 520 : 440,
                downloadButton,
                cancelButton,
                skipButton,
                cancelButton,
                downloadButton);
    }

    private static void dismissSpinner(SpinnerDialog spinner) {
        if (spinner != null) {
            spinner.dismiss();
        }
    }

    private static int getSkippedUpdateCode(Activity activity) {
        SharedPreferences prefs = PreferenceManager.getDefaultSharedPreferences(activity);
        return prefs.getInt(PREF_SKIPPED_UPDATE_CODE, 0);
    }

    private static void saveSkippedUpdateCode(Activity activity, int code) {
        SharedPreferences prefs = PreferenceManager.getDefaultSharedPreferences(activity);
        prefs.edit().putInt(PREF_SKIPPED_UPDATE_CODE, code).apply();
    }

    public static void openUrl(Activity activity, String url) {
        if (activity == null || TextUtils.isEmpty(url)) {
            return;
        }
        try {
            activity.startActivity(new Intent(Intent.ACTION_VIEW, Uri.parse(url)));
        } catch (ActivityNotFoundException | SecurityException e) {
            showToast(activity, "未找到可用浏览器");
        }
    }

    private static void runOnUiThreadSafely(Activity activity, Runnable runnable) {
        if (activity == null || activity.isFinishing()) {
            return;
        }
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.JELLY_BEAN_MR1 && activity.isDestroyed()) {
            return;
        }
        activity.runOnUiThread(runnable);
    }

    private static void showToast(Activity activity, String message) {
        Toast.makeText(activity, message, Toast.LENGTH_SHORT).show();
    }

    private static final class ManifestResponse {
        @SerializedName("android")
        private AndroidRelease android;
    }

    private static final class AndroidRelease {
        @SerializedName("version_code")
        private int versionCode;
        @SerializedName("version_name")
        private String versionName;
        @SerializedName("release_notes")
        private String releaseNotes;
        @SerializedName("download_url")
        private String downloadUrl;
        @SerializedName("force")
        private boolean force;
    }
}
