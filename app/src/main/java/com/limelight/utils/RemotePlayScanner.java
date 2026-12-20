package com.limelight.utils;

import android.Manifest;
import android.app.AlertDialog;
import android.app.Dialog;
import android.app.DialogFragment;
import android.content.pm.PackageManager;
import android.content.res.Configuration;
import android.graphics.Matrix;
import android.graphics.Rect;
import android.graphics.SurfaceTexture;
import android.hardware.Camera;
import android.os.Build;
import android.os.Bundle;
import android.view.Surface;
import android.view.TextureView;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Toast;

import com.google.zxing.BarcodeFormat;
import com.google.zxing.BinaryBitmap;
import com.google.zxing.DecodeHintType;
import com.google.zxing.MultiFormatReader;
import com.google.zxing.PlanarYUVLuminanceSource;
import com.google.zxing.ReaderException;
import com.google.zxing.common.HybridBinarizer;
import com.limelight.R;
import com.limelight.nvstream.http.QrPairing;
import com.limelight.ui.AppDialog;

import java.io.IOException;
import java.util.Collections;
import java.util.EnumMap;
import java.util.List;
import java.util.Map;

/** In-app QR scanner for Remote Play invitations and StarCore LAN pairing. */
@SuppressWarnings("deprecation")
public final class RemotePlayScanner extends DialogFragment implements TextureView.SurfaceTextureListener {
    private Camera camera;
    private TextureView preview;
    private Camera.Size previewSize;
    private boolean previewAxesSwapped;
    private Rect previewCrop;
    private int cameraDisplayRotation;
    public interface Result {
        void accept(String invitation);
    }

    private Result result;
    private boolean pairing;
    private boolean p2pLink;
    private boolean permissionRequested;
    private View cancel;

    void setResult(Result result) {
        this.result = result;
    }

    public void setPairingResult(Result result) {
        pairing = true;
        p2pLink = false;
        setResult(result);
    }

    public void setP2PLinkResult(Result result) {
        p2pLink = true;
        pairing = false;
        setResult(result);
    }

    @Override
    public Dialog onCreateDialog(Bundle state) {
        View content = getActivity().getLayoutInflater().inflate(R.layout.dialog_remote_play_scan, null);
        if (p2pLink) {
            android.widget.TextView title = content.findViewById(R.id.remotePlayScanTitle);
            title.setText("扫描新设备二维码");
        } else if (pairing) {
            android.widget.TextView title = content.findViewById(R.id.remotePlayScanTitle);
            title.setText(R.string.qr_pair_scan);
        }
        preview = content.findViewById(R.id.remotePlayScanPreview);
        updatePreviewViewportHeight();
        preview.setSurfaceTextureListener(this);
        preview.setOnClickListener(v -> triggerTapAutoFocus());
        cancel = content.findViewById(R.id.remotePlayScanCancel);
        cancel.setOnClickListener(v -> dismiss());
        return AppDialog.createCustomDialog(getActivity(), content, true);
    }

    @Override
    public void onStart() {
        super.onStart();
        AppDialog.showCustomDialog(getActivity(), (AlertDialog) getDialog(), 0.85f, 440, cancel, cancel, cancel);
    }

    @Override
    public void onDestroyView() {
        closeCamera();
        if (preview != null) {
            preview.setSurfaceTextureListener(null);
        }
        cancel = null;
        preview = null;
        super.onDestroyView();
    }

    @Override
    public void onConfigurationChanged(Configuration newConfig) {
        super.onConfigurationChanged(newConfig);
        if (preview != null) {
            updatePreviewViewportHeight();
        }
        if (camera != null && getActivity().getWindowManager().getDefaultDisplay().getRotation()
                != cameraDisplayRotation) {
            closeCamera();
            openCamera();
        }
    }

    private void updatePreviewViewportHeight() {
        int height = Math.min(UiHelper.dpToPx(getActivity(), 300),
                getResources().getDisplayMetrics().heightPixels / 2);
        ViewGroup.LayoutParams params = preview.getLayoutParams();
        if (params.height != height) {
            params.height = height;
            preview.setLayoutParams(params);
        }
    }

    private void updatePreviewTransform() {
        if (preview == null || previewSize == null || preview.getWidth() == 0 || preview.getHeight() == 0) {
            return;
        }
        int width = preview.getWidth();
        int height = preview.getHeight();
        int orientedWidth = previewAxesSwapped ? previewSize.height : previewSize.width;
        int orientedHeight = previewAxesSwapped ? previewSize.width : previewSize.height;
        double scale = Math.max((double) width / orientedWidth, (double) height / orientedHeight);
        Matrix transform = new Matrix();
        transform.setScale((float) (scale * orientedWidth / width), (float) (scale * orientedHeight / height),
                width / 2f, height / 2f);
        preview.setTransform(transform);

        // Frame callbacks use sensor coordinates. Use the same centered crop for decoding.
        int cropWidth = Math.max(1, (int) Math.round((previewAxesSwapped ? height : width) / scale));
        int cropHeight = Math.max(1, (int) Math.round((previewAxesSwapped ? width : height) / scale));
        int left = (previewSize.width - cropWidth) / 2;
        int top = (previewSize.height - cropHeight) / 2;
        previewCrop = new Rect(left, top, left + cropWidth, top + cropHeight);
    }

    @Override
    public void onResume() {
        super.onResume();
        if (result == null) {
            // The invitation form is recreated after a process or configuration restart.
            dismissAllowingStateLoss();
        } else if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.M &&
                getActivity().checkSelfPermission(Manifest.permission.CAMERA) != PackageManager.PERMISSION_GRANTED) {
            if (!permissionRequested) {
                permissionRequested = true;
                requestPermissions(new String[] {Manifest.permission.CAMERA}, 1);
            }
        } else {
            openCamera();
        }
    }

    @Override
    public void onRequestPermissionsResult(int requestCode, String[] permissions, int[] grants) {
        super.onRequestPermissionsResult(requestCode, permissions, grants);
        if (requestCode == 1) {
            if (grants.length > 0 && grants[0] == PackageManager.PERMISSION_GRANTED) {
                openCamera();
            } else {
                unavailable();
            }
        }
    }

    @Override
    public void onSurfaceTextureAvailable(SurfaceTexture texture, int width, int height) {
        if (isResumed() && (Build.VERSION.SDK_INT < Build.VERSION_CODES.M ||
                getActivity().checkSelfPermission(Manifest.permission.CAMERA) == PackageManager.PERMISSION_GRANTED)) {
            openCamera();
        }
    }

    @Override
    public void onSurfaceTextureSizeChanged(SurfaceTexture texture, int width, int height) {
        updatePreviewTransform();
    }

    @Override
    public boolean onSurfaceTextureDestroyed(SurfaceTexture texture) {
        closeCamera();
        return true;
    }

    @Override
    public void onSurfaceTextureUpdated(SurfaceTexture texture) {}

    @Override
    public void onPause() {
        closeCamera();
        super.onPause();
    }

    private void openCamera() {
        if (preview == null || !preview.isAvailable() || camera != null || getActivity() == null) {
            return;
        }
        try {
            Camera.CameraInfo info = new Camera.CameraInfo();
            int cameraId = 0;
            for (int i = 0; i < Camera.getNumberOfCameras(); i++) {
                Camera.getCameraInfo(i, info);
                if (info.facing == Camera.CameraInfo.CAMERA_FACING_BACK) {
                    cameraId = i;
                    break;
                }
            }
            Camera.getCameraInfo(cameraId, info);
            camera = Camera.open(cameraId);
            cameraDisplayRotation = getActivity().getWindowManager().getDefaultDisplay().getRotation();
            int degrees = cameraDisplayRotation == Surface.ROTATION_90 ? 90
                    : cameraDisplayRotation == Surface.ROTATION_180 ? 180
                    : cameraDisplayRotation == Surface.ROTATION_270 ? 270 : 0;
            int orientation = info.facing == Camera.CameraInfo.CAMERA_FACING_FRONT
                    ? (720 - info.orientation - degrees) % 360 : (info.orientation - degrees + 360) % 360;
            camera.setDisplayOrientation(orientation);
            Camera.Parameters parameters = camera.getParameters();
            Camera.Size bestSize = chooseBestPreviewSize(parameters.getSupportedPreviewSizes());
            if (bestSize != null) {
                parameters.setPreviewSize(bestSize.width, bestSize.height);
            }
            List<String> focusModes = parameters.getSupportedFocusModes();
            if (focusModes != null) {
                if (focusModes.contains(Camera.Parameters.FOCUS_MODE_CONTINUOUS_PICTURE)) {
                    parameters.setFocusMode(Camera.Parameters.FOCUS_MODE_CONTINUOUS_PICTURE);
                } else if (focusModes.contains(Camera.Parameters.FOCUS_MODE_AUTO)) {
                    parameters.setFocusMode(Camera.Parameters.FOCUS_MODE_AUTO);
                }
            }
            try {
                camera.setParameters(parameters);
            } catch (RuntimeException ignored) {
            }
            Camera.Size size = camera.getParameters().getPreviewSize();
            previewSize = size;
            previewAxesSwapped = orientation == 90 || orientation == 270;
            updatePreviewTransform();
            camera.setPreviewTexture(preview.getSurfaceTexture());
            camera.startPreview();
            MultiFormatReader reader = new MultiFormatReader();
            Map<DecodeHintType, Object> hints = new EnumMap<>(DecodeHintType.class);
            hints.put(DecodeHintType.POSSIBLE_FORMATS, Collections.singletonList(BarcodeFormat.QR_CODE));
            hints.put(DecodeHintType.TRY_HARDER, Boolean.TRUE);
            reader.setHints(hints);
            readFrame(camera, reader, size);
        } catch (IOException | RuntimeException failure) {
            unavailable();
        }
    }

    private void readFrame(Camera active, MultiFormatReader reader, Camera.Size size) {
        active.setOneShotPreviewCallback((data, source) -> {
            android.app.Activity activity = getActivity();
            if (camera != source || activity == null) {
                return;
            }
            Rect crop = previewCrop;
            if (crop == null) {
                readFrame(active, reader, size);
                return;
            }
            new Thread(() -> {
                String value = null;
                try {
                    PlanarYUVLuminanceSource luminance = new PlanarYUVLuminanceSource(data,
                            size.width, size.height, crop.left, crop.top, crop.width(), crop.height(), false);
                    value = reader.decodeWithState(new BinaryBitmap(new HybridBinarizer(luminance))).getText();
                } catch (ReaderException ignored) {
                    reader.reset();
                    try {
                        // Full-frame fallback catches slightly off-center monitor QR codes
                        PlanarYUVLuminanceSource full = new PlanarYUVLuminanceSource(data,
                                size.width, size.height, 0, 0, size.width, size.height, false);
                        value = reader.decodeWithState(new BinaryBitmap(new HybridBinarizer(full))).getText();
                    } catch (ReaderException ignoredFull) {
                    }
                } finally {
                    reader.reset();
                }
                String decoded = value;
                activity.runOnUiThread(() -> {
                    if (camera != source) {
                        return;
                    }
                    boolean matched = false;
                    if (decoded != null && result != null) {
                        String trimmed = decoded.trim();
                        if (p2pLink) {
                            matched = trimmed.startsWith("p2plink://c/")
                                    || trimmed.startsWith("p2plink://z/")
                                    || trimmed.startsWith("p2plink://invite/")
                                    || trimmed.matches("\\d{6}");
                        } else {
                            matched = trimmed.startsWith(pairing ? QrPairing.PREFIX : "mpr1:");
                        }
                    }
                    if (matched) {
                        closeCamera();
                        dismissAllowingStateLoss();
                        result.accept(decoded.trim());
                    } else {
                        readFrame(active, reader, size);
                    }
                });
            }, "Host QR scanner").start();
        });
    }

    private void unavailable() {
        closeCamera();
        if (getActivity() != null) {
            Toast.makeText(getActivity(), pairing ? R.string.qr_pair_camera_unavailable : R.string.remote_play_scan_unavailable, Toast.LENGTH_LONG).show();
        }
        dismissAllowingStateLoss();
    }

    private Camera.Size chooseBestPreviewSize(List<Camera.Size> sizes) {
        if (sizes == null || sizes.isEmpty()) {
            return null;
        }
        Camera.Size best = null;
        int bestPixels = 0;
        for (Camera.Size s : sizes) {
            int pixels = s.width * s.height;
            // Prefer sharp HD preview up to 1920x1080 for crisp QR decoding without frame lag
            if (s.width <= 1920 && s.height <= 1080 && pixels > bestPixels) {
                best = s;
                bestPixels = pixels;
            }
        }
        return best != null ? best : sizes.get(0);
    }

    private void triggerTapAutoFocus() {
        Camera active = camera;
        if (active == null) {
            return;
        }
        try {
            active.autoFocus((success, cam) -> {});
        } catch (RuntimeException ignored) {
        }
    }

    private void closeCamera() {
        previewSize = null;
        previewCrop = null;
        if (camera != null) {
            camera.release();
            camera = null;
        }
    }
}
