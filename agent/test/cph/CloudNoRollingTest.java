package cph;

import com.code42.backup.DataDeDuplication;
import com.code42.backup.handler.BackupHandlerUtilities;

/**
 * Asks the native rolling decision with the arguments the backup handler
 * passes (FULL is hard-coded there, both size limits are 1 GB).
 *
 * <p>Without the agent a server destination rolls for every file. With
 * {@code --agent} it never rolls, while other destinations keep the native
 * answer.
 */
public final class CloudNoRollingTest {

    private static final long LIMIT = 1_000_000_000L;

    public static void main(String[] args) throws Exception {
        boolean agent = args.length > 0 && args[0].equals("--agent");
        if (agent) {
            Class.forName("com.code42.backup.handler.BackupHandlerUtilities");
            if (!Agent.APPLIED.contains("cloud-no-rolling")) throw new AssertionError("cloud-no-rolling not applied by the agent");
        }
        for (DataDeDuplication dedup : DataDeDuplication.values()) {
            for (long size : new long[]{0, 1_000_000, LIMIT - 1, LIMIT, 2_000_000_000L}) {
                for (boolean newFile : new boolean[]{false, true}) {
                    for (boolean noCompress : new boolean[]{false, true}) {
                        boolean cloud = rolling(true, false, dedup, newFile, size, noCompress);
                        boolean nativeCloud = nativeAnswer(true, false, dedup, newFile, size, noCompress);
                        if (cloud != (agent ? false : nativeCloud)) {
                            throw new AssertionError("server destination, dedup=" + dedup + ", size=" + size + ": rolling=" + cloud);
                        }
                        for (boolean local : new boolean[]{false, true}) {
                            boolean other = rolling(false, local, dedup, newFile, size, noCompress);
                            if (other != nativeAnswer(false, local, dedup, newFile, size, noCompress)) {
                                throw new AssertionError("other destination changed, local=" + local + ", dedup=" + dedup + ", size=" + size);
                            }
                        }
                    }
                }
            }
        }
        if (!agent && !rolling(true, false, DataDeDuplication.FULL, false, 2_000_000_000L, true)) {
            throw new AssertionError("native FULL no longer rolls for a server destination; recheck the patch");
        }
        System.out.println("CloudNoRollingTest PASS" + (agent ? " (agent)" : " (native)"));
    }

    private static boolean rolling(boolean cloud, boolean local, DataDeDuplication dedup, boolean newFile, long size, boolean noCompress) {
        return BackupHandlerUtilities.isRollingEnabled(cloud, local, dedup, LIMIT, LIMIT, newFile, size, noCompress);
    }

    /** The 12.1.1 decision, as decompiled from BackupHandlerUtilities. */
    private static boolean nativeAnswer(boolean cloud, boolean local, DataDeDuplication dedup, boolean newFile, long size, boolean noCompress) {
        if (dedup == DataDeDuplication.FULL) return true;
        if (!cloud && dedup == DataDeDuplication.MINIMAL) return false;
        if (noCompress) return false;
        if (local) return !newFile && size < LIMIT;
        return size < LIMIT;
    }

    private CloudNoRollingTest() {
    }
}
