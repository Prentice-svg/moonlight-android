package com.limelight.p2plink;

import android.annotation.SuppressLint;
import android.app.Activity;
import android.content.Intent;
import android.graphics.Color;
import android.net.Uri;
import android.os.Bundle;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.ViewGroup;
import android.webkit.JsResult;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.Button;
import android.widget.LinearLayout;
import android.widget.TextView;
import android.widget.Toast;

/**
 * Built-in P2P Multi-Host & 3-Route Management Activity embedded inside Moonlight Android.
 * Displays the local multi-host control dashboard (http://127.0.0.1:19877) where the user can
 * pair 3700X / Mac mini M4 via master password or 6-digit code and switch routes in 1 tap.
 */
public class P2PLinkActivity extends Activity {
    private WebView webView;

    @SuppressLint("SetJavaScriptEnabled")
    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);

        P2PLinkManager.getInstance().ensureStarted(this);

        LinearLayout root = new LinearLayout(this);
        root.setOrientation(LinearLayout.VERTICAL);
        root.setBackgroundColor(Color.parseColor("#080D1A"));
        root.setFitsSystemWindows(true);

        // Top action bar
        LinearLayout bar = new LinearLayout(this);
        bar.setOrientation(LinearLayout.HORIZONTAL);
        bar.setGravity(Gravity.CENTER_VERTICAL);
        bar.setBackgroundColor(Color.parseColor("#111A2E"));
        int padH = dp(14);
        int padV = dp(10);
        bar.setPadding(padH, padV, padH, padV);

        TextView title = new TextView(this);
        title.setText("P2P 多主机与线路");
        title.setTextColor(Color.parseColor("#E8EEFC"));
        title.setTextSize(TypedValue.COMPLEX_UNIT_SP, 17);
        title.getPaint().setFakeBoldText(true);
        LinearLayout.LayoutParams titleLp = new LinearLayout.LayoutParams(0, ViewGroup.LayoutParams.WRAP_CONTENT, 1f);
        bar.addView(title, titleLp);

        Button doneBtn = new Button(this);
        doneBtn.setText("完成并同步主机");
        doneBtn.setTextColor(Color.WHITE);
        doneBtn.setBackgroundColor(Color.parseColor("#2563EB"));
        doneBtn.setPadding(dp(14), dp(6), dp(14), dp(6));
        doneBtn.setOnClickListener(v -> {
            P2PLinkManager.getInstance().resetSyncCache();
            finish();
        });
        bar.addView(doneBtn);

        root.addView(bar, new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT));

        // Embedded dark WebView for local multi-host UI
        webView = new WebView(this);
        webView.setBackgroundColor(Color.parseColor("#080D1A"));
        WebSettings ws = webView.getSettings();
        ws.setJavaScriptEnabled(true);
        ws.setDomStorageEnabled(true);
        ws.setDatabaseEnabled(true);
        ws.setCacheMode(WebSettings.LOAD_NO_CACHE);

        webView.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
                Uri uri = request.getUrl();
                if (uri != null && !"127.0.0.1".equals(uri.getHost())) {
                    try {
                        startActivity(new Intent(Intent.ACTION_VIEW, uri));
                    } catch (Exception ignored) {
                    }
                    return true;
                }
                return false;
            }
        });
        webView.setWebChromeClient(new WebChromeClient() {
            @Override
            public boolean onJsAlert(WebView view, String url, String message, JsResult result) {
                Toast.makeText(P2PLinkActivity.this, message, Toast.LENGTH_SHORT).show();
                result.confirm();
                return true;
            }
        });

        root.addView(webView, new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, 0, 1f));
        setContentView(root);

        // Give Go engine a tiny head start on very first cold launch
        webView.postDelayed(() -> {
            if (!isFinishing() && webView != null) {
                webView.loadUrl(P2PLinkManager.getInstance().getUiUrl());
            }
        }, 350);
    }

    @Override
    public void onBackPressed() {
        P2PLinkManager.getInstance().resetSyncCache();
        super.onBackPressed();
    }

    @Override
    protected void onDestroy() {
        if (webView != null) {
            webView.destroy();
            webView = null;
        }
        super.onDestroy();
    }

    private int dp(int v) {
        return (int) TypedValue.applyDimension(
                TypedValue.COMPLEX_UNIT_DIP, v, getResources().getDisplayMetrics());
    }
}
