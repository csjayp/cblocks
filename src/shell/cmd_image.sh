#!/bin/sh
#
# Copyright (c) 2020 Christian S.J. Peron
# All rights reserved.
#
# Redistribution and use in source and binary forms, with or without
# modification, are permitted provided that the following conditions
# are met:
# 1. Redistributions of source code must retain the above copyright
#    notice, this list of conditions and the following disclaimer.
# 2. Redistributions in binary form must reproduce the above copyright
#    notice, this list of conditions and the following disclaimer in the
#    documentation and/or other materials provided with the distribution.
#
# THIS SOFTWARE IS PROVIDED BY THE AUTHOR AND CONTRIBUTORS ``AS IS'' AND
# ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT LIMITED TO, THE
# IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR A PARTICULAR PURPOSE
# ARE DISCLAIMED.  IN NO EVENT SHALL THE AUTHOR OR CONTRIBUTORS BE LIABLE
# FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL, EXEMPLARY, OR CONSEQUENTIAL
# DAMAGES (INCLUDING, BUT NOT LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS
# OR SERVICES; LOSS OF USE, DATA, OR PROFITS; OR BUSINESS INTERRUPTION)
# HOWEVER CAUSED AND ON ANY THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT
# LIABILITY, OR TORT (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY
# OUT OF THE USE OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF
# SUCH DAMAGE.
#
. "$(dirname "$0")/common.sh"
data_dir=$1

humanize()
{
    #
    # On FreeBSD, test integer operations operate on uintmax_t which is
    # 64 bits (on 64 bit architectures). They are also using strtoimax
    # to convert the operands which should give us enough room to process
    # sizes for multi-terrabyte images.
    #
    # Note using IEC SI (1000 bytes per kilobyte)
    #
    val="$1"
    if [ "$val" -lt 1000 ]; then
        printf "${val}B"
        return
    fi
    if [ "$val" -ge 1000 ] && [ "$val" -lt 1000000 ]; then
        quo=$(echo "$val / 1000" | bc -l)
        printf "%.2fK" "${quo}"
        return
    fi
    if [ "$val" -ge 1000000 ] && [ "$val" -lt 1000000000 ]; then
        quo=$(echo "$val / 1000000" | bc -l)
        printf "%.2fM" "${quo}"
        return
    fi
    if [ "$val" -ge 1000000000 ]; then
        quo=$(echo "$val / 1000000000" | bc -l)
        printf "%.2fG" "${quo}"
    fi
}

ret_bytes_transferred()
{
    cat $1 | grep -F 'bytes transferred' | awk '{ print $1 }'
}

#
# Print the image table. Each column is as wide as its longest value
# (or its header), so long image names and tags are never truncated.
# Rows are built tab separated because CREATED contains a space.
#
print_image_summary()
{
    {
        if [ "$quiet" -eq 0 ]; then
            printf "IMAGE\tTAG\tSIZE\tCREATED\n"
        fi
        for link in $(symlinks); do
            _base=$(basename "$link")
            _img="${_base%%:*}"
            _tag="${_base#*:}"
            target=$(readlink "$link")
            _size="Unknown"
            if [ -f "$target/TOTALS" ]; then
                _int=$(ret_bytes_transferred "$target/TOTALS")
                _size=$(humanize "$_int")
            fi
            eval $(stat -s "$target")
            _date_string=$(date -r "$st_birthtime" "+%Y-%m-%d %H:%M:%S")
            printf "%s\t%s\t%s\t%s\n" "$_img" "$_tag" "$_size" \
              "$_date_string"
        done
    } | awk -F'\t' '
        {
            for (i = 1; i <= NF; i++) {
                cell[NR, i] = $i
                if (length($i) > w[i])
                    w[i] = length($i)
            }
            rows = NR
        }
        END {
            fmt = "%-" w[1] "s  %-" w[2] "s  %" w[3] "s  %s\n"
            for (r = 1; r <= rows; r++)
                printf fmt, cell[r, 1], cell[r, 2], cell[r, 3], cell[r, 4]
        }'
}

quiet=0
while getopts "R:t:i:n:" opt; do
    case $opt in
        R)
            data_dir="$OPTARG"
            ;;  
    esac
done
shift $((OPTIND - 1))
# Client options follow "--" (see dispatch_generic_command()).
for arg in "$@"; do
    case "$arg" in
    -q)
        quiet=1
        ;;
    esac
done

print_image_summary
