package com.limelight;

import android.app.Activity;
import android.content.Context;
import android.content.Intent;
import android.graphics.Outline;
import android.os.Bundle;
import android.view.View;
import android.view.ViewOutlineProvider;
import android.widget.ImageView;
import android.widget.TextView;

import com.limelight.utils.UpdateChecker;

/**
 * Clean, self-hosted About screen for P2P·月光.
 * All third-party Axixi / StarCore / donation / social links have been removed.
 */
public class AboutActivity extends BaseActivity {

    private static final String PRIVATE_HUB_URL = "https://derp.prentice.top/hub";

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        setContentView(R.layout.activity_about);

        findViewById(R.id.iv_back).setOnClickListener(v -> finish());

        TextView tvVersion = findViewById(R.id.tv_version);
        tvVersion.setText("版本 v" + BuildConfig.VERSION_NAME + " · Build " + BuildConfig.VERSION_CODE);

        ImageView ivLogo = findViewById(R.id.iv_logo);
        ivLogo.setClipToOutline(true);
        ivLogo.setOutlineProvider(new ViewOutlineProvider() {
            @Override
            public void getOutline(View view, Outline outline) {
                outline.setRoundRect(0, 0, view.getWidth(), view.getHeight(), dp(AboutActivity.this, 20));
            }
        });

        findViewById(R.id.card_check_update).setOnClickListener(v ->
                UpdateChecker.checkForUpdates(this, true));

        findViewById(R.id.card_open_hub).setOnClickListener(v ->
                UpdateChecker.openUrl(this, PRIVATE_HUB_URL));

        findViewById(R.id.card_stream_logs).setOnClickListener(v ->
                startActivity(new Intent(this, StreamLogFilesActivity.class)));
    }

    /** Kept only for binary compatibility with unused legacy activity classes. */
    public static void showSponsoredQrDialog(Activity activity) {
        // Intentionally disabled in P2P·月光
    }

    public static int dp(Context context, int value) {
        return Math.round(context.getResources().getDisplayMetrics().density * value);
    }
}
